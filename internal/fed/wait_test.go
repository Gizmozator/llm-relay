// Shared convergence deadline for the federation test harness (ticket #32).
//
// Every wait that uses this bounds something that ALWAYS converges: a peer
// registers, a catalog materializes, a frame routes, a channel closes. On an
// idle machine these land in milliseconds, but the suite runs under -race
// with the whole package's goroutines — and in CI, until the Makefile split,
// every other package's tests too — competing for the same cores. The old
// scattered 2-5 s bounds were blown at ~3 s under that load (identical tree
// green standalone at 0.3 s), so they are replaced by one generous bound set
// once here. A convergence wait that needs more than this is a real bug to
// fix, not a timeout to raise.
//
// Deliberately NOT this constant:
//   - negative assertions ("nothing happened within X") — those must stay
//     short or the suite gets slow; each carries a local comment;
//   - simulated upstream generation delays (newEngine's delay argument);
//   - option values that ARE the behavior under test (HelloTimeout,
//     PingInterval, PongTimeout, TouchThrottle);
//   - small per-iteration poll intervals inside a bounded loop.
package fed_test

import "time"

// fedWaitTimeout bounds every eventually-converges wait in the fed suite.
const fedWaitTimeout = 20 * time.Second
