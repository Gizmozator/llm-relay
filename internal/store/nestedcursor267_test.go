// #267 — structural guard against the nested-query-under-open-cursor shape.
//
// The v0.5.2 whole-repo OCR scan (finding B.18) flagged the peering share
// helpers for issuing a second query on the 4-connection pool while a rows
// cursor was still open. #230 refuted the live wedge — database/sql releases
// a DRAINED cursor's connection synchronously inside the final Next() (the
// driver answers SQLITE_DONE with io.EOF, so the auto-release path is
// unconditional) — which proved the tree clean TODAY, not that it stays
// clean. This file ports that audit into a package test so a regression of
// the shape fails `make ci` instead of wedging a dashboard under load:
//
//	TestNoNestedQueriesUnderOpenCursors
//	    walks the AST of every non-test Go file under internal/ and cmd/ and
//	    fails on any Query/QueryContext/Exec/ExecContext acquire that runs
//	    while an earlier *sql.Rows on the SAME handle is neither fully
//	    drained nor closed. Deterministic (pure syntax, zero timing), and
//	    required by the ticket to pass on the current tree.
//
//	TestNestedCursorAuditCanaries
//	    proves the auditor non-vacuous: planted violation shapes MUST be
//	    flagged (exact counts, so a weakened rule dies), planted clean shapes
//	    MUST pass.
//
// Rules, and the reasoning each exclusion carries:
//
//   - Every acquire (Query/QueryContext/Exec/ExecContext) is checked against
//     the cursors open at its position; a Query that BOTH acquires and opens a
//     cursor is checked as an acquire first, then recorded as an open.
//   - A cursor is RELEASED by an explicit v.Close() (the deferred form never
//     runs mid-function, so it does not release) or by a `for v.Next()` loop
//     that can only end by exhaustion. A `return` inside the loop body does
//     NOT count as an early escape: the returning path leaves the function,
//     so any consumer positioned after the loop is reachable only via
//     completed exhaustion — i.e. drained. Only break/goto can rejoin control
//     after the loop with the cursor possibly undrained, and those invalidate
//     the drain.
//   - Same-handle only (normalized receiver expression text). Cross-handle
//     concurrency (rows on one handle while a query runs on another) is the
//     normal bounded-pool operating mode, guarded by ctx deadlines and
//     busy_timeout, not a cursor regression; policing it would flag half the
//     tree.
//   - A handle that is syntactically a transaction (assigned from Begin/
//     BeginTx in the same function) is exempt: the tx pins ONE connection for
//     its whole life, so draining a cursor inside it never creates a second
//     acquire/release cycle — there is nothing to wedge.
//   - QueryRow is not an acquire: its connection is held synchronously until
//     Scan returns, so it cannot nest under a later acquire.
//
// Limitations, stated so the guard is not over-trusted: the analysis is
// syntactic, not a type checker. (a) A query hidden behind a wrapper function
// (a helper that calls db.Query for the caller) is invisible; (b) closures
// (func literals) are skipped wholesale — their control flow and queries run
// detached from lexical position, so analyzing them positionally would invent
// both false positives and false negatives; a regression that MOVES a query
// into a goroutine closure slips through; (c) receiver aliases (d := db)
// break same-handle matching. This is a regression fence for the shape the
// scan flagged, not a proof of absence.

package store_test

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

// ---------------------------------------------------------------- event model

type curKind int

const (
	curConsumer curKind = iota // Query/QueryContext/Exec/ExecContext — needs a connection
	curOpen                    // v := handle.Query(...) — pins a pooled connection
	curClose                   // v.Close() — releases now; the defer form does not
	curDrain                   // for v.Next(){…} with no break/goto escape — released at loop end
	curBroken                  // for v.Next(){…} WITH an escape — informational, never releases
)

type curEvent struct {
	pos      token.Pos
	rank     int // sweep order at equal positions: acquires check BEFORE the open they record
	kind     curKind
	varName  string
	recv     string // normalized receiver expression text
	deferred bool   // curClose via defer — never releases mid-function
	line     int
	text     string // rendered acquire call, for the violation message
}

type curViolation struct {
	file  string
	cLine int
	cText string
	v     string // the undrained rows variable
	oLine int    // where that cursor was opened
	oRecv string
	hint  string // extra context, e.g. the escaping loop's line
}

// acquireNames are the calls that take a pooled connection.
var acquireNames = map[string]bool{
	"Query": true, "QueryContext": true, "Exec": true, "ExecContext": true,
}

// ------------------------------------------------------------------ collecting

func recvText(fset *token.FileSet, e ast.Expr) string {
	var buf bytes.Buffer
	if err := printer.Fprint(&buf, fset, e); err != nil {
		return "?"
	}
	return strings.TrimSpace(buf.String())
}

func callText(fset *token.FileSet, c *ast.CallExpr) string {
	var buf bytes.Buffer
	if err := printer.Fprint(&buf, fset, c); err != nil {
		return "?"
	}
	s := strings.Join(strings.Fields(buf.String()), " ")
	if len(s) > 110 {
		s = s[:107] + "..."
	}
	return s
}

// rowsLoopVar reports the rows variable a `for v.Next()` loop iterates.
func rowsLoopVar(f *ast.ForStmt) (string, bool) {
	call, ok := f.Cond.(*ast.CallExpr)
	if !ok {
		return "", false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Next" {
		return "", false
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok || id.Name == "_" {
		return "", false
	}
	return id.Name, true
}

// loopEscapes reports whether control can leave the loop body early with the
// cursor possibly undrained: any goto (they can jump anywhere, including past
// the loop), an unlabeled break/goto that binds to THIS loop (not to a nested
// for/switch/select), or a break labeled with the loop's own label. A return
// does NOT escape for this purpose — see the file header: the returning path
// cannot reach a consumer after the loop. Func-literal bodies are skipped:
// their control flow belongs to the closure.
func loopEscapes(body *ast.BlockStmt, loopLabel *ast.Ident) bool {
	found := false
	var walk func(n ast.Node, depth int)
	var walkStmts func(list []ast.Stmt, depth int)
	walkStmts = func(list []ast.Stmt, depth int) {
		for _, s := range list {
			if s == nil || found {
				continue
			}
			walk(s, depth)
		}
	}
	walk = func(n ast.Node, depth int) {
		if found || n == nil {
			return
		}
		switch x := n.(type) {
		case *ast.FuncLit:
			// closure: skip subtree entirely
		case *ast.ReturnStmt:
			// not an escape of THIS loop — see file header
		case *ast.BranchStmt:
			if x.Tok != token.BREAK && x.Tok != token.GOTO {
				return
			}
			if x.Tok == token.GOTO {
				// the parser resolves a goto's label against the target, so
				// every goto arrives labeled; a goto can leave the loop for
				// anywhere (including past it, cursor open) — conservative:
				// it always escapes
				found = true
				return
			}
			if x.Label != nil {
				// a labeled break escapes only when it targets THIS loop;
				// one targeting an outer labeled loop leaves that loop, not
				// ours
				if loopLabel != nil && x.Label.Name == loopLabel.Name {
					found = true
				}
				return
			}
			if depth == 0 {
				found = true
			}
		case *ast.ForStmt:
			walkStmts([]ast.Stmt{x.Init, x.Body}, depth+1)
		case *ast.RangeStmt:
			walkStmts([]ast.Stmt{x.Body}, depth+1)
		case *ast.SwitchStmt:
			walkStmts([]ast.Stmt{x.Init, x.Body}, depth+1)
		case *ast.TypeSwitchStmt:
			walkStmts([]ast.Stmt{x.Init, x.Assign, x.Body}, depth+1)
		case *ast.SelectStmt:
			walkStmts([]ast.Stmt{x.Body}, depth+1)
		case *ast.LabeledStmt:
			walk(x.Stmt, depth)
		case *ast.BlockStmt:
			walkStmts(x.List, depth)
		case *ast.IfStmt:
			walkStmts([]ast.Stmt{x.Init, x.Body, x.Else}, depth)
		case *ast.CaseClause:
			walkStmts(x.Body, depth)
		case *ast.CommClause:
			walkStmts(x.Body, depth)
		case *ast.DeclStmt:
			// declarations carry no reachable control flow of this loop
		default:
			ast.Inspect(n, func(c ast.Node) bool {
				if c == n || found {
					return c != n
				}
				walk(c, depth)
				return true
			})
		}
	}
	walk(body, 0)
	return found
}

// addLoopEvent records a `for v.Next()` loop as a release-at-exhaustion
// (curDrain) or, if it can exit early, as informational-only (curBroken).
func addLoopEvent(add func(curEvent), fnLine int, f *ast.ForStmt, v string, lbl *ast.Ident) {
	if loopEscapes(f.Body, lbl) {
		add(curEvent{pos: f.Pos(), rank: 2, kind: curBroken, varName: v, line: fnLine})
	} else {
		add(curEvent{pos: f.End(), rank: 2, kind: curDrain, varName: v, line: fnLine})
	}
}

// collectFunc gathers the positional events of one function declaration.
func collectFunc(fset *token.FileSet, fn *ast.FuncDecl) ([]curEvent, map[string]bool) {
	var events []curEvent
	txNames := map[string]bool{}
	line := func(p token.Pos) int { return fset.Position(p).Line }
	add := func(e curEvent) { events = append(events, e) }

	recordClose := func(call *ast.CallExpr, deferred bool) {
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Close" {
			return
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok || id.Name == "_" {
			return
		}
		add(curEvent{pos: call.Pos(), rank: 2, kind: curClose, varName: id.Name, deferred: deferred, line: line(call.Pos())})
	}

	// recordAssign watches for `v := handle.Query(…)` (opens a cursor) and
	// `tx := handle.Begin(…)` (marks a tx-scoped handle).
	recordAssign := func(lhs []ast.Expr, rhs []ast.Expr) {
		if len(rhs) != 1 {
			return
		}
		call, ok := rhs[0].(*ast.CallExpr)
		if !ok {
			return
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return
		}
		id, ok := lhs[0].(*ast.Ident)
		if !ok {
			return
		}
		switch sel.Sel.Name {
		case "Query", "QueryContext":
			if id.Name == "_" {
				return
			}
			add(curEvent{pos: call.Pos(), rank: 1, kind: curOpen, varName: id.Name, recv: recvText(fset, sel.X), line: line(call.Pos())})
		case "Begin", "BeginTx":
			txNames[id.Name] = true
		}
	}

	ast.Inspect(fn, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			return false // closures skipped wholesale — see file header
		case *ast.AssignStmt:
			if x.Tok == token.DEFINE || x.Tok == token.ASSIGN {
				recordAssign(x.Lhs, x.Rhs)
			}
			return true
		case *ast.ValueSpec:
			if len(x.Values) == 1 {
				recordAssign(identsOf(x.Names), x.Values)
			}
			return true
		case *ast.DeferStmt:
			recordClose(x.Call, true)
			return true
		case *ast.ExprStmt:
			if call, ok := x.X.(*ast.CallExpr); ok {
				recordClose(call, false)
			}
			return true
		case *ast.ForStmt:
			if v, ok := rowsLoopVar(x); ok {
				addLoopEvent(add, line(x.Pos()), x, v, nil)
			}
			return true
		case *ast.LabeledStmt:
			// labels wrap the statement — a labeled rows loop is seen here
			// with its label, which labeled breaks may target
			if f, ok := x.Stmt.(*ast.ForStmt); ok {
				if v, ok := rowsLoopVar(f); ok {
					addLoopEvent(add, line(x.Pos()), x.Stmt.(*ast.ForStmt), v, x.Label)
				}
			}
			return true
		case *ast.CallExpr:
			sel, ok := x.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if acquireNames[sel.Sel.Name] {
				add(curEvent{pos: x.Pos(), rank: 0, kind: curConsumer, recv: recvText(fset, sel.X), line: line(x.Pos()), text: callText(fset, x)})
			}
			return true
		}
		return true
	})
	return events, txNames
}

func identsOf(names []*ast.Ident) []ast.Expr {
	out := make([]ast.Expr, len(names))
	for i, n := range names {
		out[i] = n
	}
	return out
}

// -------------------------------------------------------------------- sweeping

func auditAST(fset *token.FileSet, src *ast.File, path string) []curViolation {
	var violations []curViolation
	hints := map[string]string{} // rows var -> context from an escaping loop
	for _, decl := range src.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		events, txNames := collectFunc(fset, fn)
		sort.SliceStable(events, func(i, j int) bool {
			if events[i].pos != events[j].pos {
				return events[i].pos < events[j].pos
			}
			return events[i].rank < events[j].rank
		})
		open := map[string]curEvent{}
		for _, e := range events {
			switch e.kind {
			case curConsumer:
				// checked BEFORE the open this same call may record (rank 0
				// < rank 1), so an acquire never flags against itself
				for v, o := range open {
					if o.recv != e.recv {
						continue
					}
					if txNames[o.recv] {
						continue // tx pins one connection for its life — nothing to wedge
					}
					violations = append(violations, curViolation{
						file:  path,
						cLine: e.line,
						cText: e.text,
						v:     v,
						oLine: o.line,
						oRecv: o.recv,
						hint:  hints[v],
					})
				}
			case curOpen:
				open[e.varName] = e
				delete(hints, e.varName)
			case curClose:
				if !e.deferred {
					delete(open, e.varName)
					delete(hints, e.varName)
				}
			case curDrain:
				delete(open, e.varName)
				delete(hints, e.varName)
			case curBroken:
				hints[e.varName] = fmt.Sprintf(" (the %s loop at :%d can exit early)", e.varName, e.line)
			}
		}
	}
	sort.Slice(violations, func(i, j int) bool {
		if violations[i].file != violations[j].file {
			return violations[i].file < violations[j].file
		}
		return violations[i].cLine < violations[j].cLine
	})
	return violations
}

func auditSource(fset *token.FileSet, path, root string) ([]curViolation, error) {
	src, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		return nil, err
	}
	name := path
	if rel, relErr := filepath.Rel(root, path); relErr == nil {
		name = rel
	}
	return auditAST(fset, src, name), nil
}

func renderViolations(vs []curViolation) string {
	var b strings.Builder
	for _, v := range vs {
		fmt.Fprintf(&b, "  %s:%d: %s — while %s (opened at :%d on handle %q) is undrained and unclosed%s\n",
			v.file, v.cLine, v.cText, v.v, v.oLine, v.oRecv, v.hint)
	}
	return b.String()
}

// ------------------------------------------------------------------ repo walk

// TestNoNestedQueriesUnderOpenCursors is the regression fence (#267): no
// non-test Go file under internal/ or cmd/ may take a connection on a handle
// while an earlier rows cursor on that SAME handle is undrained and unclosed.
// On the 4-connection pool, N concurrent callers of such a shape each need a
// second connection mid-flight and the pool wedges — every holder waits for
// a connection only another holder can release. The tree is clean today
// (#230's refutation, re-proved here by the canaries and this walk); the
// point is that it STAYS clean structurally, not by review memory.
func TestNoNestedQueriesUnderOpenCursors(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed — cannot locate the repo root")
	}
	root, err := filepath.Abs(filepath.Join(filepath.Dir(thisFile), "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, dir := range []string{filepath.Join(root, "internal"), filepath.Join(root, "cmd")} {
		err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				switch d.Name() {
				case "testdata", "node_modules", "dist", ".git":
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go") {
				files = append(files, p)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(files) < 50 {
		t.Fatalf("only %d Go files scanned — the walk is misrooted or the tree shrank away", len(files))
	}
	fset := token.NewFileSet()
	var all []curViolation
	for _, p := range files {
		vs, err := auditSource(fset, p, root)
		if err != nil {
			t.Errorf("%s: parse: %v", p, err)
			continue
		}
		all = append(all, vs...)
	}
	t.Logf("audited %d non-test Go files under internal/ and cmd/ (root assets.go is embed-only, no SQL)", len(files))
	if len(all) == 0 {
		return
	}
	shown := all
	if len(shown) > 40 {
		shown = shown[:40]
	}
	t.Fatalf("%d nested-query-under-open-cursor site(s): each holds a pooled connection across a second acquire on the same handle — with the 4-connection pool, concurrent callers wedge it. Drain the cursor (for v.Next(){…} to exhaustion), Close() it explicitly, and only then take the next connection on the handle; or keep the cursor inside one tx, which pins a single connection for its life (#267).\n%s... and %d more",
		len(all), renderViolations(shown), len(all)-len(shown))
}

// ------------------------------------------------------------------- canaries

// runAuditOnSource parses src and runs the same auditor the repo walk uses.
func runAuditOnSource(t *testing.T, name, src string) []curViolation {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, 0)
	if err != nil {
		t.Fatalf("fixture %s does not parse: %v", name, err)
	}
	return auditAST(fset, f, name)
}

// TestNestedCursorAuditCanaries proves the auditor is not vacuous: every
// planted violation shape is flagged with the EXACT count (a rule weakened to
// miss one still dies here), and every planted clean shape passes. The BAD
// fixtures are the shapes #230's audit had to prove absent from the tree.
func TestNestedCursorAuditCanaries(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want int
		why  string
	}{
		{
			name: "query-under-fresh-cursor",
			src: `package fixture
func bad(db *sql.DB) {
	rows, err := db.Query("SELECT id FROM t")
	if err != nil { panic(err) }
	defer rows.Close()
	other, err := db.QueryContext(ctx, "SELECT id FROM u")
	_, _ = other, err
}`,
			want: 1,
			why:  "the B.18 shape verbatim: second acquire with the first cursor open (defer does not release mid-function)",
		},
		{
			name: "exec-under-open-cursor",
			src: `package fixture
func bad(db *sql.DB) {
	rows, err := db.Query("SELECT id FROM t")
	if err != nil { panic(err) }
	defer rows.Close()
	_, err = db.Exec("DELETE FROM t WHERE id=1")
	_ = err
}`,
			want: 1,
			why:  "Exec acquires a connection exactly like Query — same wedge",
		},
		{
			name: "break-out-of-loop-then-query",
			src: `package fixture
func bad(db *sql.DB) {
	rows, err := db.Query("SELECT id FROM t")
	if err != nil { panic(err) }
	defer rows.Close()
	for rows.Next() {
		break
	}
	other, err := db.Query("SELECT id FROM u")
	_, _ = other, err
}`,
			want: 1,
			why:  "a break rejoins control after the loop with the cursor possibly undrained — the drain does not count as release",
		},
		{
			name: "query-inside-rows-loop",
			src: `package fixture
func bad(db *sql.DB) {
	rows, err := db.Query("SELECT id FROM t")
	if err != nil { panic(err) }
	defer rows.Close()
	for rows.Next() {
		other, err := db.Query("SELECT id FROM u")
		_, _ = other, err
	}
}`,
			want: 1,
			why:  "an acquire inside the loop runs before the loop-end release — the classic write-per-row-under-cursor shape",
		},
		{
			name: "goto-out-of-rows-loop",
			src: `package fixture
func bad(db *sql.DB) bool {
	rows, err := db.Query("SELECT id FROM t")
	if err != nil { panic(err) }
	defer rows.Close()
	for rows.Next() {
		if rows == nil {
			goto out
		}
	}
out:
	other, err := db.Query("SELECT id FROM u")
	_, _ = other, err
	return true
}`,
			want: 1,
			why:  "goto out of the rows loop escapes the drain; the acquire after the label sees the open cursor",
		},
		{
			name: "drain-then-query",
			src: `package fixture
func good(db *sql.DB) {
	rows, err := db.Query("SELECT id FROM t")
	if err != nil { panic(err) }
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return
		}
	}
	other, err := db.QueryContext(ctx, "SELECT id FROM u")
	_, _ = other, err
}`,
			want: 0,
			why:  "exhaustion releases the connection synchronously (the #230 refutation); the return-in-loop does NOT invalidate the drain for consumer-reachability purposes",
		},
		{
			name: "explicit-close-then-query",
			src: `package fixture
func good(db *sql.DB) {
	rows, err := db.Query("SELECT id FROM t")
	if err != nil { panic(err) }
	for rows.Next() {
	}
	if err := rows.Err(); err != nil { panic(err) }
	rows.Close()
	other, err := db.Query("SELECT id FROM u")
	_, _ = other, err
}`,
			want: 0,
			why:  "the two-phase fix shape: scan, Close, then query",
		},
		{
			name: "tx-scoped-nesting-is-safe",
			src: `package fixture
func good(db *sql.DB) {
	tx, err := db.Begin()
	if err != nil { panic(err) }
	defer tx.Rollback()
	rows, err := tx.Query("SELECT id FROM t")
	if err != nil { panic(err) }
	defer rows.Close()
	for rows.Next() {
		if _, err := tx.Exec("DELETE FROM t"); err != nil { panic(err) }
		break
	}
}`,
			want: 0,
			why:  "the tx pins ONE connection for its whole life — cursor nesting inside it creates no second acquire/release cycle, nothing to wedge",
		},
		{
			name: "cross-handle-is-not-same-handle",
			src: `package fixture
func good(a *sql.DB, b *sql.DB) {
	rows, err := a.Query("SELECT id FROM t")
	if err != nil { panic(err) }
	defer rows.Close()
	other, err := b.Query("SELECT id FROM u")
	_, _ = other, err
}`,
			want: 0,
			why:  "different handles: ordinary bounded-pool concurrency, not the cursor regression class",
		},
		{
			name: "chunked-open-drain-close-repeat",
			src: `package fixture
func good(db *sql.DB, ids []int64) {
	for start := 0; start < len(ids); start += 900 {
		rows, err := db.Query("SELECT id FROM t")
		if err != nil { panic(err) }
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil { panic(err) }
	}
}`,
			want: 0,
			why:  "the store.go chunk shape: each iteration closes before the next opens",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := runAuditOnSource(t, c.name+".go", c.src)
			if len(got) != c.want {
				t.Fatalf("%s: %d violation(s), want %d — %s\n%s", c.name, len(got), c.want, c.why, renderViolations(got))
			}
		})
	}
}
