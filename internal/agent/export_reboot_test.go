package agent

import "time"

// SetRebootDelayForTest shortens the pause between acknowledging a host reboot
// and running the host command, and returns the function that restores it.
func SetRebootDelayForTest(d time.Duration) (restore func()) {
	old := rebootDelay
	rebootDelay = d
	return func() { rebootDelay = old }
}
