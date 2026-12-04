// Package admission is the per-model admission gate (ticket #33): when a
// model row carries a concurrency limit, at most that many requests run on
// the row at once; the excess waits in two FIFO lists (priority, batch) and
// is released in arrival order as running requests finish. An owner
// fast-pass lets the backend owner (and, in allowlist mode, listed users)
// jump the batch backlog — never into extra slots, only ahead of the queue.
//
// The state is pure in-memory: a restart clears queues and windows, exactly
// like InFlight. There is no HTTP here — the proxy calls Acquire around its
// upstream walk and defers the returned release.
//
// Timer model (hard requirement): no busy loop, no periodic tick. Releases
// come from events (a stream ends → slot free → evaluate → release or hold)
// plus ONE armed one-shot time.Timer per model queue, set to the earliest
// pending deadline among {holdback expiry, window expiry, earliest waiter
// timeout}. On fire the predicates are re-evaluated, waiters are released or
// expired, and the timer re-arms to the next deadline or stops. An idle
// queue consumes nothing.
package admission

import (
	"container/list"
	"context"
	"errors"
	"sync"
	"time"
)

// Fast-pass modes (models.fastpass_mode).
const (
	ModeOff       = "off"
	ModeOwner     = "owner"
	ModeAllowlist = "allowlist"
)

// NormalizeMode maps any mode string onto a valid one: unknown or empty
// values fail closed to ModeOff. Every writer of fastpass_mode (local PATCH
// validation, federation materialization of peer-supplied frames) routes
// through this single normalizer so the enum can never drift per call site.
func NormalizeMode(mode string) string {
	switch mode {
	case ModeOwner, ModeAllowlist:
		return mode
	default:
		return ModeOff
	}
}

// Acquire failure sentinels. The proxy maps both to 429 + Retry-After for a
// single-model request, and to "try the next ranked group member" for a
// group request (pre-first-byte walk).
var (
	// ErrQueueFull means the batch waiting room is at depth: fail fast with
	// Retry-After instead of parking in a queue that will likely time out.
	ErrQueueFull = errors.New("admission: model queue full")
	// ErrQueueTimeout means the waiter's QUEUE_MAX_WAIT_SECONDS expired.
	ErrQueueTimeout = errors.New("admission: model queue wait expired")
)

// Knobs are the server-wide queue sizing (env-tunable, see internal/config).
type Knobs struct {
	// IdleWindow keeps the priority window armed this long past the last
	// priority stream's end (FASTPASS_IDLE_WINDOW, default 300 s). The tail
	// holds the reduced limit between the owner's consecutive requests so
	// batch traffic cannot flood in between them.
	IdleWindow time.Duration
	// Holdback is how long a freed slot is reserved for priority traffic
	// after a priority request ENDS (FASTPASS_HOLD_SECONDS, default 5 s):
	// the owner's agent harness needs time to process the response and
	// issue the next request. It never delays priority traffic.
	Holdback time.Duration
	// MaxWaiting overrides the batch waiting-room depth; 0 = default to the
	// gate's limit (concurrency_limit, or fastpass_limit when that is the
	// only gate) so the worst-case wait stays ≈ one service time.
	MaxWaiting int64
	// MaxWait is QUEUE_MAX_WAIT_SECONDS (default 300 s): a waiter past it is
	// expired with ErrQueueTimeout.
	MaxWait time.Duration
	// RetryAfter is QUEUE_RETRY_AFTER_SECONDS (default 10 s), the fixed
	// Retry-After the proxy stamps on a 429.
	RetryAfter time.Duration
}

// DefaultKnobs mirrors the shipped env defaults (config.go keeps the same
// numbers in its envDefault tags).
func DefaultKnobs() Knobs {
	return Knobs{
		IdleWindow: 300 * time.Second,
		Holdback:   5 * time.Second,
		MaxWaiting: 0,
		MaxWait:    300 * time.Second,
		RetryAfter: 10 * time.Second,
	}
}

// Spec is one model row's gate configuration, rebuilt from the resolved row
// on every request — an admin PATCH takes effect on the next request
// without any reload hook.
type Spec struct {
	ModelID          int64
	ConcurrencyLimit int64   // models.concurrency_limit; 0 = no permanent gate
	FastpassMode     string  // ModeOff | ModeOwner | ModeAllowlist
	FastpassUserIDs  []int64 // allowlist side (owner is always priority in allowlist mode)
	FastpassSchedule string  // "HH:MM-HH:MM" or "" (all day)
	FastpassLimit    int64   // armed dynamic limit X; 0 = dynamic limit off
	FastpassSlots    int64   // P: max concurrent priority streams; 0 = unlimited
	OwnerUserID      int64   // backends.owner_user_id; 0 = no owner
}

// waiter outcomes.
const (
	outcomePending = iota
	outcomeReleased
	outcomeTimeout
)

// waiter is one queued request. ch is closed exactly once, when the waiter
// is decided (released or timed out); outcome says which. inList is the
// element's position in its FIFO list — removal on client disconnect is
// O(1) through it.
type waiter struct {
	ch       chan struct{}
	outcome  int
	priority bool
	userID   int64 // requester — lets the live drill-down count per-user depth
	deadline time.Time
	inList   *list.Element
}

// queue is one model row's state. All fields are guarded by Manager.mu (one
// lock for all queues, like InFlight: every critical section here is a few
// instructions, a per-queue lock would buy nothing and double the locking
// subtlety).
type queue struct {
	modelID int64
	spec    Spec // latest seen (refreshed on every Acquire)

	running     int // requests holding a slot (admitted, incl. pass-through)
	runningPrio int // of those, the priority ones

	lastPrioEnd time.Time // when the last priority stream ended (zero = never)
	holdUntil   time.Time // batch-release holdback after that end

	prio  *list.List // FIFO of *waiter, priority class
	batch *list.List // FIFO of *waiter, batch class

	timer *time.Timer // single one-shot per queue, Reset on every change
}

// Manager owns the per-model queues.
type Manager struct {
	mu     sync.Mutex
	knobs  Knobs
	queues map[int64]*queue
	now    func() time.Time // test seam; time.Now in production
}

func New(k Knobs) *Manager {
	return &Manager{knobs: k, queues: map[int64]*queue{}, now: time.Now}
}

// NewWithClock is the test seam: a deterministic clock with real timers
// would desync, so tests drive short Knobs against the real clock instead;
// the hook exists for predicates that need a fixed instant.
func NewWithClock(k Knobs, now func() time.Time) *Manager {
	m := New(k)
	m.now = now
	return m
}

// RetryAfter is the duration the proxy stamps on a 429 Retry-After.
func (m *Manager) RetryAfter() time.Duration { return m.knobs.RetryAfter }

// MaxWait is the queue's wait budget. The proxy bounds the TOTAL admission
// wait across a group retry-walk with it: each candidate gets the budget
// MINUS the time already spent waiting in this walk, so a request can never
// consume len(candidates)×MaxWait of a held connection.
func (m *Manager) MaxWait() time.Duration { return m.knobs.MaxWait }

// Acquire blocks until the request holds a slot on spec.ModelID, the context
// is canceled, or the queue rejects it. The returned release function is
// idempotent and MUST be deferred for the whole request (streams included)
// once acquired. Errors: ErrQueueFull (batch room at depth), ErrQueueTimeout
// (wait expired), or ctx.Err() (client gone — the waiter removed itself in
// O(1), consumed no slot).
//
// A request already queued keeps its position across window/schedule
// boundaries; running requests are never touched (admission-only, no
// preemption). Queue-jump class is evaluated HERE (mode + schedule), the
// limit window is a pure predicate over timestamps.
func (m *Manager) Acquire(ctx context.Context, spec Spec, userID int64) (func(), error) {
	return m.acquire(ctx, spec, userID, m.knobs.MaxWait)
}

// AcquireWait is Acquire with an explicit wait budget: the waiter expires
// after min(wait, MaxWait) of queueing (wait ≤ 0 means "admit now or not at
// all" — the fast path still runs, only the WAIT is cut). The proxy's group
// walk uses it to share ONE MaxWait budget across all candidates.
func (m *Manager) AcquireWait(ctx context.Context, spec Spec, userID int64, wait time.Duration) (func(), error) {
	if wait > m.knobs.MaxWait {
		wait = m.knobs.MaxWait
	}
	return m.acquire(ctx, spec, userID, wait)
}

func (m *Manager) acquire(ctx context.Context, spec Spec, userID int64, wait time.Duration) (func(), error) {
	// Pre-lock fast path (review round, note a): a row that can NEVER gate
	// — no permanent gate, no dynamic gate, fast-pass off (a mode that is
	// neither owner nor allowlist can hold no priority class and can never
	// arm a window) — needs no queue state at all: no lock, no map entry,
	// the literal byte-for-byte pre-#33 path for the common row.
	if spec.ConcurrencyLimit == 0 && spec.FastpassLimit == 0 &&
		spec.FastpassMode != ModeOwner && spec.FastpassMode != ModeAllowlist {
		return func() {}, nil
	}
	m.mu.Lock()
	q := m.queues[spec.ModelID]
	if q == nil {
		q = &queue{modelID: spec.ModelID, prio: list.New(), batch: list.New()}
		m.queues[spec.ModelID] = q
	}
	q.spec = spec
	now := m.now()
	prio := isPriority(&spec, userID) && inSchedule(spec.FastpassSchedule, now)

	// No gate in either state (limit 0 unarmed, dynamic off): today's
	// byte-for-byte pass-through. Still counted so the window predicate and
	// the live views see the stream.
	if !m.gateActive(q, now) {
		q.running++
		if prio {
			q.runningPrio++
		}
		m.mu.Unlock()
		return m.releaseFunc(spec.ModelID, prio), nil
	}

	if prio {
		// Priority is exempt from the waiting cap — there is always room
		// for the fast-pass. "Front" means the priority CLASS drains first;
		// within the class order is strict FIFO (two simultaneous priority
		// requests keep arrival order — naive front-insertion would reverse
		// them).
		if q.prio.Len() == 0 && m.canAdmit(q, true, now) {
			q.running++
			q.runningPrio++
			m.mu.Unlock()
			return m.releaseFunc(spec.ModelID, true), nil
		}
	} else if q.batch.Len() == 0 && !m.holdActive(q, now) && m.canAdmit(q, false, now) {
		q.running++
		m.mu.Unlock()
		return m.releaseFunc(spec.ModelID, false), nil
	} else if int64(q.batch.Len()) >= m.depth(q) {
		m.mu.Unlock()
		return nil, ErrQueueFull
	}

	w := &waiter{ch: make(chan struct{}), priority: prio, userID: userID,
		deadline: now.Add(wait)}
	if prio {
		w.inList = q.prio.PushBack(w)
	} else {
		w.inList = q.batch.PushBack(w)
	}
	m.armTimerLocked(q, now)
	m.mu.Unlock()

	release := m.releaseFunc(spec.ModelID, prio)
	select {
	case <-w.ch:
		m.mu.Lock()
		timedOut := w.outcome == outcomeTimeout
		m.mu.Unlock()
		if timedOut {
			return nil, ErrQueueTimeout
		}
		return release, nil
	case <-ctx.Done():
		m.mu.Lock()
		released := false
		if w.inList != nil {
			// Still queued: leave the list, consume no slot, write no
			// metering row. The departure itself can open the gate: a
			// priority head is held at the slot cap only while batch
			// waits (canAdmit), so removing the last batch waiter makes
			// it admissible NOW — without a drain it would sit until its
			// deadline and eat a spurious ErrQueueTimeout while a slot
			// stood free. Re-arm in case this waiter held the earliest
			// deadline.
			q.remove(w)
			m.drainLocked(q, m.now())
			m.armTimerLocked(q, m.now())
		} else {
			// Decided concurrently (release won the race): the slot is
			// ours — take it and hand it straight back rather than leak it.
			released = w.outcome == outcomeReleased
		}
		m.mu.Unlock()
		if released {
			release()
		}
		return nil, ctx.Err()
	}
}

// releaseFunc returns the idempotent slot release for one admitted request.
func (m *Manager) releaseFunc(modelID int64, prio bool) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			q := m.queues[modelID]
			if q == nil || q.running == 0 {
				return
			}
			q.running--
			if prio {
				if q.runningPrio > 0 {
					q.runningPrio--
				}
				q.lastPrioEnd = m.now()
				if m.knobs.Holdback > 0 {
					q.holdUntil = q.lastPrioEnd.Add(m.knobs.Holdback)
				}
			}
			// A slot freed: the only event that needs no timer.
			m.drainLocked(q, m.now())
			m.armTimerLocked(q, m.now())
		})
	}
}

// QueueState is one row's live queue view for the batch snapshot.
type QueueState struct {
	Queued int  // waiting depth right now
	Armed  bool // priority window open on this row
}

// Snapshots is the batch view for the poll paths (live dashboard,
// utilization): ONE lock acquisition for all rows, so a page poll costs one
// mutex trip instead of one per row. Missing rows are absent from the map.
// A nil Manager returns an empty map. userID = 0 counts every waiter; a
// non-zero id counts only that user's waiters (same 0-means-all convention
// as InFlight snapshots) — the admin live drill-down passes its filter so
// `active − queued` never mixes a user-scoped numerator with a row-total
// one (ticket #33 reviewer round, finding 9). The armed flag is a row
// property and is never user-scoped.
func (m *Manager) Snapshots(ids []int64, userID int64) map[int64]QueueState {
	out := make(map[int64]QueueState, len(ids))
	if m == nil {
		return out
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	for _, id := range ids {
		q, ok := m.queues[id]
		if !ok {
			continue
		}
		n := 0
		if userID == 0 {
			n = q.prio.Len() + q.batch.Len()
		} else {
			for _, l := range []*list.List{q.prio, q.batch} {
				for e := l.Front(); e != nil; e = e.Next() {
					if e.Value.(*waiter).userID == userID {
						n++
					}
				}
			}
		}
		out[id] = QueueState{Queued: n, Armed: m.armed(q, now)}
	}
	return out
}

// Snapshot is one row's live queue view: waiting depth and whether the
// priority window is armed right now (drives the dashboard/utilization
// "queued next to active" display). A nil Manager reports idle.
func (m *Manager) Snapshot(modelID int64) (queued int, armed bool) {
	if m == nil {
		return 0, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	q := m.queues[modelID]
	if q == nil {
		return 0, false
	}
	return q.prio.Len() + q.batch.Len(), m.armed(q, m.now())
}

// ---------------------------------------------------------------- predicates

// isPriority is the fast-pass class of a user for one spec: the backend
// owner in owner/allowlist mode, plus the listed users in allowlist mode.
// The daily schedule is the caller's check (Acquire), so the window never
// arms outside it and priority never jumps outside it either.
func isPriority(s *Spec, userID int64) bool {
	if userID == 0 {
		return false // synthetic/unauthenticated identities are never priority
	}
	switch s.FastpassMode {
	case ModeOwner:
		return s.OwnerUserID > 0 && userID == s.OwnerUserID
	case ModeAllowlist:
		if s.OwnerUserID > 0 && userID == s.OwnerUserID {
			return true
		}
		for _, id := range s.FastpassUserIDs {
			if id == userID {
				return true
			}
		}
	}
	return false
}

// armed is the priority window: a priority stream is running on the row OR
// one ended within IdleWindow — and only inside the daily schedule (schedule
// end disarms immediately, no 5-min tail). It gates the DYNAMIC limit only;
// the queue-jump works whenever fast-pass is on, armed or not.
func (m *Manager) armed(q *queue, now time.Time) bool {
	s := &q.spec
	if s.FastpassMode != ModeOwner && s.FastpassMode != ModeAllowlist {
		return false
	}
	if !inSchedule(s.FastpassSchedule, now) {
		return false
	}
	if q.runningPrio > 0 {
		return true
	}
	return !q.lastPrioEnd.IsZero() && now.Sub(q.lastPrioEnd) <= m.knobs.IdleWindow
}

// effectiveLimit is the dynamic-limit switch: fastpass_limit while the window
// is armed (0 = dynamic limit off → the permanent limit stands), else
// concurrency_limit. Each 0 = unlimited; the knobs are independent.
func (m *Manager) effectiveLimit(q *queue, now time.Time) int64 {
	if m.armed(q, now) && q.spec.FastpassLimit > 0 {
		return q.spec.FastpassLimit
	}
	return q.spec.ConcurrencyLimit
}

// gateActive says whether this row queues anything at all right now: a
// permanent limit, or a dynamic limit while the window is armed ("let batch
// run wild until the owner shows up, then squeeze to X").
func (m *Manager) gateActive(q *queue, now time.Time) bool {
	return q.spec.ConcurrencyLimit > 0 ||
		(q.spec.FastpassLimit > 0 && m.armed(q, now))
}

// prioCap is the effective priority concurrency cap: P, clamped to
// fastpass_limit while the dynamic limit is armed (min(P, X)). 0 = unlimited.
func (m *Manager) prioCap(q *queue, now time.Time) int64 {
	p := q.spec.FastpassSlots
	if m.armed(q, now) && q.spec.FastpassLimit > 0 && (p == 0 || p > q.spec.FastpassLimit) {
		p = q.spec.FastpassLimit
	}
	return p
}

// holdActive says a holdback reservation is gating batch traffic right now:
// the window is armed and a priority stream ended within Holdback. Shared by
// drainLocked and the arrival fast path (#137) so both agree: without the
// arrival check, a batch request landing while the batch list happens to be
// empty takes the slot just reserved for the owner's next request, and keeps
// doing so for every arrival until a backlog builds — defeating the
// reservation under continuous batch traffic.
func (m *Manager) holdActive(q *queue, now time.Time) bool {
	return m.armed(q, now) && now.Before(q.holdUntil)
}

// canAdmit is the on-arrival admission test for a class whose queue is
// empty. The priority cap is a GUARANTEE for batch, not a wall: at the cap
// with batch demand waiting, priority waits; with the batch queue empty the
// priority request spills into the free slot (idle capacity serves someone).
func (m *Manager) canAdmit(q *queue, prio bool, now time.Time) bool {
	limit := m.effectiveLimit(q, now)
	if limit > 0 && int64(q.running) >= limit {
		return false
	}
	if prio {
		if p := m.prioCap(q, now); p > 0 && int64(q.runningPrio) >= p && q.batch.Len() > 0 {
			return false
		}
	}
	return true
}

// depth is the batch waiting-room bound: QUEUE_MAX_WAITING when set, else
// the gate's limit — the gate that creates the queue (concurrency_limit, or
// fastpass_limit when that is the only gate). Depth = limit keeps the
// worst-case wait ≈ one average service time and held connections ≤ 2N.
func (m *Manager) depth(q *queue) int64 {
	if m.knobs.MaxWaiting > 0 {
		return m.knobs.MaxWaiting
	}
	if q.spec.ConcurrencyLimit > 0 {
		return q.spec.ConcurrencyLimit
	}
	if q.spec.FastpassLimit > 0 {
		return q.spec.FastpassLimit
	}
	return 0
}

// ---------------------------------------------------------------- release

// drainLocked releases queued waiters into free capacity: the priority head
// when admissible, else the batch head unless a holdback is active. With an
// unlimited effective limit (window closed, no permanent gate) EVERY waiter
// releases at once in per-class FIFO order — the queue stops queueing and
// the engine's own queue absorbs the burst.
func (m *Manager) drainLocked(q *queue, now time.Time) {
	for {
		limit := m.effectiveLimit(q, now)
		if limit > 0 && int64(q.running) >= limit {
			return
		}
		// Holdback: freed slots go only to priority traffic for a moment
		// after a priority stream ends — inside the armed window only.
		hold := m.holdActive(q, now)
		if e := q.prio.Front(); e != nil && m.canAdmit(q, true, now) {
			w := e.Value.(*waiter)
			q.prio.Remove(e)
			w.inList = nil
			w.outcome = outcomeReleased
			q.running++
			q.runningPrio++
			close(w.ch)
			continue
		}
		// The holdback reserves the slot for priority traffic — but when a
		// priority head is waiting and was NOT admissible just above, the
		// limit has room (the early return at the top rules that out), so
		// the head is stuck on the slot cap: priority structurally cannot
		// take the reserved slot. Idling it for the full Holdback wastes the
		// reservation while both classes wait, so treat the holdback as
		// satisfied and let the batch head through (#137).
		prioStuckOnCap := q.prio.Len() > 0
		if !hold || prioStuckOnCap {
			if e := q.batch.Front(); e != nil && m.canAdmit(q, false, now) {
				w := e.Value.(*waiter)
				q.batch.Remove(e)
				w.inList = nil
				w.outcome = outcomeReleased
				q.running++
				close(w.ch)
				continue
			}
		}
		return
	}
}

// remove drops a waiter from its list (client disconnect). Caller holds mu.
func (q *queue) remove(w *waiter) {
	if w.inList == nil {
		return
	}
	if w.priority {
		q.prio.Remove(w.inList)
	} else {
		q.batch.Remove(w.inList)
	}
	w.inList = nil
}

// ---------------------------------------------------------------- timer

// armTimerLocked sets the queue's single one-shot to the earliest pending
// deadline among {earliest waiter timeout, holdback expiry, window expiry},
// or stops it when nothing is pending. Called after every state change;
// there is no periodic tick anywhere.
//
// No generation guard: the AfterFunc closure is created ONCE and survives
// every Reset, so a seq captured at creation would be stale for all later
// fires and reject them all (this was a real bug). A fire that races a
// Reset is harmless instead — timerFired only re-evaluates pure predicates
// over (state, now), so an early fire releases nothing inadmissible and
// re-arms to the correct next deadline.
func (m *Manager) armTimerLocked(q *queue, now time.Time) {
	var next time.Time
	consider := func(t time.Time) {
		if !t.IsZero() && (next.IsZero() || t.Before(next)) {
			next = t
		}
	}
	// Waiter deadlines: with the shared walk budget (AcquireWait) a later
	// arrival can hold an EARLIER deadline than an older waiter, so the
	// head no longer carries the earliest — scan every waiter. Queues are
	// depth-bounded, so this stays O(depth).
	for _, l := range []*list.List{q.prio, q.batch} {
		for e := l.Front(); e != nil; e = e.Next() {
			consider(e.Value.(*waiter).deadline)
		}
	}
	// Holdback expiry only matters when it gates a waiting batch head.
	if m.armed(q, now) && now.Before(q.holdUntil) && q.batch.Len() > 0 {
		consider(q.holdUntil)
	}
	// Window expiry: the instant armed() flips false and the limit returns
	// toward concurrency_limit (X→N recovery releases the queue). ONLY
	// when the tail deadline is strictly in the future: armed() also holds
	// while a priority stream RUNS, no matter how stale lastPrioEnd is, so
	// a past tail deadline would arm d=0 → immediate fire → timerFired
	// re-evaluates unchanged state → re-arm d=0 → busy-loop burning CPU
	// and the single global mutex (review round; busyloop_test.go). While
	// a stream runs the window cannot expire anyway; releaseFunc re-arms
	// with a fresh lastPrioEnd at stream end.
	if m.armed(q, now) {
		if tail := q.lastPrioEnd.Add(m.knobs.IdleWindow); tail.After(now) {
			consider(tail)
		}
		if end, ok := scheduleEnd(q.spec.FastpassSchedule, now); ok {
			consider(end)
		}
	}
	if next.IsZero() {
		if q.timer != nil {
			q.timer.Stop()
		}
		return
	}
	d := next.Sub(now)
	if d < 0 {
		d = 0
	}
	if q.timer == nil {
		q.timer = time.AfterFunc(d, func() { m.timerFired(q.modelID) })
	} else {
		q.timer.Reset(d)
	}
}

// timerFired re-evaluates the predicates at the earliest deadline: expire
// waiters past their MaxWait, release whatever the (possibly recovered)
// limit now allows, then re-arm to the next deadline or stop. A fire that
// raced a Reset is harmless: everything here is a pure re-evaluation of
// (state, now).
func (m *Manager) timerFired(modelID int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	q := m.queues[modelID]
	if q == nil {
		return
	}
	now := m.now()
	for _, l := range []*list.List{q.prio, q.batch} {
		for e := l.Front(); e != nil; {
			w := e.Value.(*waiter)
			next := e.Next()
			if now.Before(w.deadline) {
				e = next
				continue // deadlines no longer ascend within a list
				// (shared walk budgets): scan every waiter, the queue is
				// depth-bounded.
			}
			l.Remove(e)
			w.inList = nil
			w.outcome = outcomeTimeout
			close(w.ch)
			e = next
		}
	}
	m.drainLocked(q, now)
	m.armTimerLocked(q, now)
}
