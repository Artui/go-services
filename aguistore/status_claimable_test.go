package aguistore

import "testing"

// An answer that matches a parked interrupt claims only a waiting thread.
func TestOnlyAWaitingThreadIsClaimable(t *testing.T) {
	for status, want := range map[string]bool{
		StatusWaiting: true,
		StatusIdle:    false,
		StatusRunning: false,
		StatusFailed:  false,
		"":            false,
	} {
		if got := claimable(status, []byte(parked), []string{"int-c1"}); got != want {
			t.Errorf("claimable(%q) = %v, want %v", status, got, want)
		}
	}
}
