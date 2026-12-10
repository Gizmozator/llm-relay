// Package hoststats samples this process's own cgroup v2 CPU and memory
// usage once a minute, feeding the federation perf page's physical-
// headroom graphs (#54, #45 phase 2). It measures the relay container/
// process only — the cgroup the process lives in — not the host machine.
//
// Sources (cgroup v2): cpu.stat's usage_usec deltas between consecutive
// samples → CPU percent of ONE core (multi-core load reads > 100, the
// docker-stats convention; no quota normalization so the number means the
// same thing with or without a cpu.max), and memory.current minus
// memory.stat's inactive_file → the working-set RAM bytes (memory.current
// alone counts page cache and reclaimable slab, which would make a box that
// just read large files look nearly out of memory while almost all of it is
// reclaimable — #137; when memory.stat is unreadable the raw current is
// used, cache included, and the reading carries a Note caption naming
// the fallback so the mixed definition is never silent — #261; that note
// rides its own field and never the failure Reason channel — #306).
//
// Degradation is the whole design: a bare-metal or cgroup-v1 run has no
// readable files, and that must surface as a caption on the charts, never
// as an error or a crash. The sampler therefore never returns errors —
// a failed read records a reason string and the ring simply stops growing
// (the chart keeps its honest gaps).
//
// Storage is an in-memory ring (ringCap samples at the sample interval —
// 7 days at 1 min), same bounded-telemetry idiom as the fed pong ring:
// this is live headroom, not ledger data, and it must not touch SQLite.
package hoststats

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// EnvCgroupPath overrides the cgroup directory (non-Docker runs, cgroup
// namespaces with an unusual mount point).
const EnvCgroupPath = "RELAY_CGROUP_PATH"

// DefaultDir is the cgroup v2 unified mount point; inside a Docker
// container it holds the container's own cpu.stat / memory.current at the
// root (the namespace mounts only the container's subtree).
const DefaultDir = "/sys/fs/cgroup"

// DefaultInterval is the sampling cadence (once a minute per the ticket).
const DefaultInterval = time.Minute

// ringCap bounds the ring: 7 days at the default 1-minute interval. A var
// so tests can shrink it (fedPerfMaxRows idiom).
var ringCap = 10080

// Sample is one observation: CPU percent (of one core) over the interval
// since the previous sample, and the cgroup working-set memory bytes at
// sample time (memory.current minus inactive_file — anonymous + unevictable
// working set, not raw RSS-with-cache; see the package comment).
type Sample struct {
	At       time.Time
	CPUPct   float64
	MemBytes int64
}

// Reading is a snapshot of the sampler's state for the API layer. The two
// caption channels are deliberately separate (#306): Reason says WHY THE
// RING IS DARK — hard failures only, the machine-side causes that earn
// remediation — while Note says WHICH METRIC DEFINITION the RAM series
// used (#261's degraded fallback) without anything being broken.
type Reading struct {
	Samples  []Sample // oldest→newest
	MemLimit int64    // memory.max in bytes; 0 = unlimited or unreadable
	Reason   string   // "" = sampling healthy; else why the ring is dark: the hard-failure caption (#81 precedence applies)
	Note     string   // "" = RAM uses the working set; else the #261 metric-definition caption for the raw-current fallback — informational, never a failure
}

// Sampler reads the cgroup files on an interval into a bounded ring.
// The zero value is not usable; construct with New/FromEnv.
type Sampler struct {
	dir      string
	interval time.Duration
	now      func() time.Time // test seam; nil = time.Now

	mu       sync.Mutex
	ring     []Sample
	head     int
	havePrev bool
	prevUsec int64
	prevWall time.Time
	memLimit int64
	reason   string
	note     string
}

// New builds a sampler for the given cgroup directory and interval; zero
// values take the defaults. now (nil = time.Now) is the clock seam tests
// use to place samples deterministically.
func New(dir string, interval time.Duration, now func() time.Time) *Sampler {
	if dir == "" {
		dir = DefaultDir
	}
	if interval <= 0 {
		interval = DefaultInterval
	}
	if now == nil {
		now = time.Now
	}
	return &Sampler{dir: dir, interval: interval, now: now}
}

// FromEnv resolves the cgroup directory from RELAY_CGROUP_PATH (falling
// back to the unified mount) and uses the default interval.
func FromEnv() *Sampler {
	return New(os.Getenv(EnvCgroupPath), 0, nil)
}

// Start primes one sample immediately and samples every interval until ctx
// ends. It returns right away; the sampler is read via Reading regardless of
// whether Start was called (an unstarted sampler reports "no samples yet").
func (s *Sampler) Start(ctx context.Context) {
	go func() {
		s.SampleNow()
		t := time.NewTicker(s.interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.SampleNow()
			}
		}
	}()
}

// SampleNow takes one sample synchronously. The first call only primes the
// usage_usec baseline (a CPU percent needs two readings); every later call
// appends a sample when the counters moved sanely, and records a reason
// when the cgroup is unreadable or — on the separate Note channel — a
// metric-definition note when memory.stat forced the raw-current fallback
// (#261; the channels stay separate so a working-but-degraded sampler is
// never classified as a failure, #306). A read that SUCCEEDS resets BOTH
// caption channels: the reason clear is the blip self-heal — a transient
// cpu.stat/memory.current failure must never outlive the cgroup's recovery
// (#306) — while the implausible-delta gap return observes nothing, so it
// neither stamps nor clears either. Never panics, never errors.
func (s *Sampler) SampleNow() {
	usec, cpuErr := readUsec(filepath.Join(s.dir, "cpu.stat"))
	mem, memDegraded, memErr := readWorkingSet(filepath.Join(s.dir, "memory.current"), filepath.Join(s.dir, "memory.stat"))
	now := s.now()

	s.mu.Lock()
	defer s.mu.Unlock()
	if cpuErr != nil {
		s.reason = "cpu.stat unreadable at " + s.dir + " (" + cpuErr.Error() + ")"
		return
	}
	if memErr != nil {
		s.reason = "memory.current unreadable at " + s.dir + " (" + memErr.Error() + ")"
		return
	}
	// #261: the fallback changes the RAM series' metric definition
	// mid-stream, so it must never be silent. The degraded read still
	// lands (a caption must not cost the chart its points), but every
	// reading taken under it carries the note saying which definition
	// produced the bytes; a healthy read clears it again. The note rides
	// the Note channel, NEVER Reason — a definition fallback is not a
	// failure, and the failure channel feeds the page's remediation
	// classification (#306). A hard failure above leaves the last note
	// standing on purpose: it describes the definition of the samples
	// already in the ring, which stays true until the next successful
	// sample recomputes it.
	note := ""
	if memDegraded != "" {
		note = "memory.stat unreadable at " + s.dir + " (" + memDegraded + "); RAM shows raw memory.current including page cache"
	}
	s.memLimit = readMemLimit(filepath.Join(s.dir, "memory.max"))
	if !s.havePrev {
		s.prevUsec, s.prevWall, s.havePrev = usec, now, true
		s.note = note
		s.reason = "" // a successful read resets the failure channel too: a blip self-heals at the next good read (#306)
		return        // baseline only: no interval to divide yet
	}
	wallUsec := int64(now.Sub(s.prevWall) / time.Microsecond)
	usecDelta := usec - s.prevUsec
	s.prevUsec, s.prevWall = usec, now
	// Bounded math (mutation-proven): a zero/negative wall delta would
	// divide by zero (+Inf/NaN into the chart) and a usage_usec that went
	// BACKWARD (counter reset — cgroup re-create) would fake negative CPU.
	// An implausibly LONG wall delta is the third bad case: prevWall only
	// advances on successful reads, so after a failed-read stretch, a
	// SIGSTOP or a host suspend (the ticker just fires late) the delta
	// averages CPU over the whole stale gap and plots that average as the
	// current bucket's peak (#137). All three are gaps, never points.
	maxWallUsec := int64(s.interval/time.Microsecond) * 3
	if wallUsec <= 0 || wallUsec > maxWallUsec || usecDelta < 0 || mem < 0 {
		return
	}
	pct := 100 * float64(usecDelta) / float64(wallUsec)
	if pct != pct { // NaN guard (belt: float math must stay finite)
		return
	}
	s.note = note
	s.reason = "" // a successful read resets the failure channel too: a blip self-heals at the next good read (#306)
	s.add(Sample{At: now, CPUPct: pct, MemBytes: mem})
}

// add appends to the ring (append until full, then overwrite oldest).
func (s *Sampler) add(sm Sample) {
	if len(s.ring) < ringCap {
		s.ring = append(s.ring, sm)
	} else {
		s.ring[s.head] = sm
	}
	s.head = (s.head + 1) % ringCap
}

// Reading snapshots the sampler: samples oldest→newest (a copy), the memory
// limit, the hard-failure reason, and the #261 metric-definition note (each
// caption field "" = nothing to say).
func (s *Sampler) Reading() Reading {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Sample, 0, len(s.ring))
	if len(s.ring) < ringCap || s.head == 0 {
		out = append(out, s.ring...)
	} else {
		out = append(out, s.ring[s.head:]...)
		out = append(out, s.ring[:s.head]...)
	}
	return Reading{Samples: out, MemLimit: s.memLimit, Reason: s.reason, Note: s.note}
}

// readUsec parses "usage_usec <n>" out of a cgroup v2 cpu.stat.
func readUsec(path string) (int64, error) {
	return readStatKey(path, "usage_usec")
}

// readWorkingSet returns the cgroup's memory working set: memory.current
// minus memory.stat's inactive_file (the OOM-killer-side approximation —
// page cache and reclaimable slab must not count toward "physical
// headroom", #137). A missing or unparseable memory.stat degrades to the
// raw current and returns the cause as a non-empty degraded note (#261):
// one series mixing two metric definitions must never be silent, so the
// caller stamps the note into Reading.Note — a definition change is not a
// failure and must never land on the Reason channel (#306). Only the
// memory.current failure is fatal.
func readWorkingSet(curPath, statPath string) (int64, string, error) {
	mem, err := readInt(curPath)
	if err != nil {
		return 0, "", err
	}
	inactive, statErr := readStatKey(statPath, "inactive_file")
	if statErr != nil {
		return mem, statErr.Error(), nil
	}
	if inactive > 0 && inactive < mem {
		mem -= inactive
	}
	return mem, "", nil
}

// readStatKey parses "<key> <n>" out of a cgroup key-value file (cpu.stat,
// memory.stat). A missing key gets a descriptive error, not os.ErrInvalid:
// the string lands verbatim in an operator-facing caption — Reading.Reason
// on the cpu.stat hard-failure path, Reading.Note on the memory.stat
// degradation path (a fatal memory.current failure returns before
// memory.stat is ever read, so its string never rides the Reason channel) —
// and "invalid argument" sent operators hunting for a bad syscall instead
// of the cgroup-v1 layout that actually causes it (#137).
func readStatKey(path, key string) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) == 2 && fields[0] == key {
			return strconv.ParseInt(fields[1], 10, 64)
		}
	}
	if err := sc.Err(); err != nil {
		return 0, err
	}
	return 0, fmt.Errorf("%s has no %s line (cgroup v1 layout?)", filepath.Base(path), key)
}

// readInt parses a single-integer cgroup file (memory.current).
func readInt(path string) (int64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	v, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil {
		return 0, err
	}
	return v, nil
}

// readMemLimit parses memory.max: "max" (unlimited) or a byte count;
// anything unreadable reports 0 (unknown) — it is display context only.
func readMemLimit(path string) int64 {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	t := strings.TrimSpace(string(b))
	if t == "max" {
		return 0
	}
	v, err := strconv.ParseInt(t, 10, 64)
	if err != nil || v < 0 {
		return 0
	}
	return v
}
