// waitTimeout mirrors remoteWaitTimeout (wait_test.go, package remote_test):
// internal tests cannot see that constant, so the value is kept in lockstep
// here. Same rule: it bounds only eventually-converges waits.
package remote

import "time"

const waitTimeout = 20 * time.Second
