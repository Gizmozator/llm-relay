// Shared convergence deadline for the federation-facing api tests
// (ticket #32 review): the same idiom as fedWaitTimeout in internal/fed.
// It bounds only eventually-converges waits — a peer comes online, a
// handshake completes, a channel close lands, a status settles. The
// federation endpoints drive the same WS stack as internal/fed, so they
// need the same generous bound under parallel load.
package api_test

import "time"

// apiWaitTimeout bounds every eventually-converges wait in these tests.
const apiWaitTimeout = 20 * time.Second
