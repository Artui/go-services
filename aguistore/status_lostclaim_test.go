package aguistore

import (
	"context"
	"testing"
)

func TestALostClaimOnAThreadThatNeverRanLeavesNoStatus(t *testing.T) {
	eachRuns(t, func(t *testing.T, s RunStore) {
		mustSave(t, s, "alice", "th1", msg("u1", "user", "Hi."))
		claimed, won, err := s.StartRun(context.Background(), "alice", "th1", "r1", []string{"int-c1"})
		if err != nil || won || claimed != nil {
			t.Fatalf("a resume of a thread that never ran: %s %v %v", claimed, won, err)
		}
		if got := row(t, s, "alice", "th1"); got.Status != "" || got.Interrupts != nil {
			t.Errorf("the lost claim left a status: %+v", got)
		}
	})
}
