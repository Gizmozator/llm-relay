// Shared convergence deadline for the remote (edge/connector) test harness
// (ticket #32 review): the same idiom as fedWaitTimeout in internal/fed.
// It bounds only eventually-converges waits — a channel comes online or
// offline, tunnel slots release, a cancellation lands, a metering row
// arrives. Deliberately NOT this constant: the PongTimeout option value and
// the fail-fast elapsed assertion in the channel-full test (both ARE the
// behavior under test), and the small per-iteration poll intervals.
package remote_test

import "time"

// remoteWaitTimeout bounds every eventually-converges wait in the remote suite.
const remoteWaitTimeout = 20 * time.Second
