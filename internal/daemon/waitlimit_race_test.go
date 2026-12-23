//go:build race

package daemon

import "time"

// waitLimit is how long a test waits for the daemon to do something, the
// writer storing its queued events or a shutdown releasing a hung request
// included. The race detector makes the store several times slower, and the
// shared CI runner slower again, so a wait that is instant on a developer's
// machine takes seconds there, and a deadline tuned to the developer's
// machine fails there and makes a passing test fail.
const waitLimit = 60 * time.Second
