// The bucketed aggregate used to paste the same three LEFT JOINs in front of
// every dimension whether or not the bucket expression named one of their
// columns. The join set now comes from the dimension itself (groupDim.joins),
// so the fairness panel's polled group_by=user_id (#146) scans usage_log alone
// — the WHERE clause of every usage filter only ever references `u.`.
//
// These pins hold both directions: a dimension that names a table alias must
// still get the join that provides it (dropping one silently changes a label or
// 500s the query), and a dimension that names none must not carry a dead one
// (that is the cost this change removes).
package store

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"llm-relay/internal/db"
)

// joinLines maps a LEFT JOIN line to the alias it introduces. Written out line
// by line rather than read off groupDim.joins, so a join added to one of the
// constants cannot hide behind that constant's own name: the pin is on the SQL
// the query gets, not on the Go identifier. The users join is listed because
// #150 moved user labelling into Go (UserLabeler) and it belongs to no bucket
// dimension any more — neither its alias nor the join itself may show up here.
//
// #169: the model_identity join (mi) is deliberately NOT in this table. It is
// read by the models join's COALESCE condition (mi.model_id), not by any
// bucket expression, so the "join present ⟺ expr names the alias" rule below
// does not apply to it — its coupling is pinned separately (mi present ⟺ the
// models join present, the two ride together in joinModels).
var joinLines = []struct{ line, alias string }{
	{"\t\tLEFT JOIN peers p ON p.id = u.fed_peer_id", "p."},
	{"\t\tLEFT JOIN models m ON m.id = COALESCE(mi.model_id, u.model_id)", "m."},
	{"\t\tLEFT JOIN users us ON us.id = u.user_id", "us."},
}

// #169: the two join lines that ride together in joinModels. The identity
// join feeds the models join's COALESCE, so it must be present exactly when
// the models join is — dropping one and not the other would either 500 the
// query (models references mi.model_id with no mi join) or silently stop
// re-attributing dead rows (mi join with no models join to consume it).
const (
	miJoinLine     = "\t\tLEFT JOIN model_identity mi ON mi.uid = u.model_uid"
	modelsJoinLine = "\t\tLEFT JOIN models m ON m.id = COALESCE(mi.model_id, u.model_id)"
)

func TestGroupDimJoinSetMatchesExpr(t *testing.T) {
	// Both scopes: the scoped by-key label is a different expression with
	// different needs, and it is the one a personal Usage view runs (#146 OCR:
	// it was paying for the peers lookup it could not read).
	for _, allUsers := range []bool{true, false} {
		for name := range groupDims {
			dim, ok := groupDimFor(name, allUsers)
			if !ok {
				t.Errorf("groupDimFor(%q, allUsers=%v) rejected a dimension the map admits", name, allUsers)
				continue
			}
			for _, jl := range joinLines {
				present := strings.Contains(dim.joins, jl.line)
				named := strings.Contains(dim.expr, jl.alias)
				if present != named {
					t.Errorf("dimension %q (allUsers=%v): join %q present=%v but the bucket expression names %q=%v "+
						"(the join set must be exactly what the expression reads)",
						name, allUsers, jl.line, present, jl.alias, named)
				}
			}
			// #169: the identity join rides with the models join — present
			// exactly when the models join is (it feeds its COALESCE).
			miPresent := strings.Contains(dim.joins, miJoinLine)
			modelsPresent := strings.Contains(dim.joins, modelsJoinLine)
			if miPresent != modelsPresent {
				t.Errorf("dimension %q (allUsers=%v): model_identity join present=%v but models join present=%v "+
					"(the identity join must ride with the models join it feeds, #169)",
					name, allUsers, miPresent, modelsPresent)
			}
		}
	}
	// The specific shapes the change is about, stated as facts rather than as a
	// rule over the map: the polled dimension is join-free, the two that
	// decorate their label keep exactly the one join they read, and the scoped
	// by-key label — which names no peer — keeps none.
	if g := groupDims["user_id"]; g.joins != "" {
		t.Errorf("user_id joins = %q, want none (the fairness panel polls this)", g.joins)
	}
	if g := groupDims["key"]; g.joins != joinPeers {
		t.Errorf("key joins = %q, want the peers join (the admin marker names the host)", g.joins)
	}
	if g := groupDims["model"]; g.joins != joinModels {
		t.Errorf("model joins = %q, want the models join (the alias fold reads it)", g.joins)
	}
	if g, _ := groupDimFor("key", false); g.joins != "" || g.expr != keyGroupExprScoped {
		t.Errorf("scoped key dim = %+v, want the scoped marker with no joins (a personal view names no peer)", g)
	}
}

// Every admitted dimension must still produce its buckets after the join set
// became conditional — including the two whose labels come from a joined table
// (by-key names the hosting peer, by-model folds the alias). A dimension that
// lost a join it needed would either error here or lose its decoration.
func TestSummarizeUsageEveryDimension(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/dims.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	u, err := CreateUser(d, "sweep", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	key, err := CreateKey(d, u.ID, "sweep-key", "hash", "sk-")
	if err != nil {
		t.Fatal(err)
	}
	peer, _, err := CreatePeer(d, "swept-spoke", u.ID)
	if err != nil {
		t.Fatal(err)
	}
	b, err := CreateBackend(d, "sweep-backend", "http://localhost:1/v1", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := CreateModel(d, b.ID, "llama-up", "sweep/llama")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE models SET alias='llama' WHERE id=?`, m.ID); err != nil {
		t.Fatal(err)
	}

	seed := func(ev *UsageEvent) {
		ev.TS = "2026-11-28T12:00:00Z"
		ev.Endpoint = "chat"
		ev.UserID = u.ID
		ev.ModelID = m.ID
		ev.ModelUpstream = "llama-up"
		ev.ClientIP = "203.0.113.9"
		ev.SessionID = "sweep-sess"
		ev.Prompt, ev.Completion, ev.CostTotal = 10, 5, 7
		ev.Status = 200
		if err := InsertUsage(d, ev); err != nil {
			t.Fatal(err)
		}
	}
	// One plain local row (asked by the alias, so the fold has something to
	// fold) and one federation row (the synthetic key, naming its peer).
	seed(&UsageEvent{KeyID: key.ID, KeyName: "sweep-key", ModelRequ: "llama"})
	seed(&UsageEvent{KeyID: 0, ModelRequ: "sweep/llama",
		FedDirection: "consumed", FedPeerID: &peer.ID})

	// Buckets come back in `ORDER BY gk` (TEXT order), so each expectation is
	// in that order.
	want := map[string][]string{
		"day":      {"2026-11-28"},
		"user":     {"sweep"},
		"user_id":  {strconv.FormatInt(u.ID, 10)},
		"key":      {"federation · swept-spoke", "sweep-key"},
		"model":    {"sweep/llama"}, // both spellings folded into the canonical name
		"ip":       {"203.0.113.9"},
		"endpoint": {"chat"},
		"session":  {"sweep-sess"},
	}
	for groupBy, exp := range want {
		_, groups, truncated, err := SummarizeUsage(context.Background(), d,
			&UsageFilter{AllUsers: true}, groupBy)
		if err != nil {
			t.Errorf("group_by=%s: %v", groupBy, err)
			continue
		}
		if truncated {
			t.Errorf("group_by=%s: truncated with two rows", groupBy)
		}
		keys := []string{}
		for _, g := range groups {
			keys = append(keys, g.Key)
		}
		if strings.Join(keys, "|") != strings.Join(exp, "|") {
			t.Errorf("group_by=%s buckets = %v, want %v", groupBy, keys, exp)
		}
	}
}
