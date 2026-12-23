//go:build !race

package daemon_test

import "time"

// remoteTestBudget is how long the daemon's connection test may take against
// the test's own tunnel. Under the race detector the daemon is several times
// slower, and the shared CI runner slower again, so a budget tuned on a
// developer's machine can expire while the tester is still working: a case
// that wants its own outcome can see the budget's timeout instead, or an
// answer cut off at the budget's edge.
const remoteTestBudget = 400 * time.Millisecond
