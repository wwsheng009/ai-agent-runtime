package team

import (
	"context"
	"testing"
)

func TestTeamRunStartApprovalMarkerIsOneShotAcrossDerivedContexts(t *testing.T) {
	base := context.Background()
	marked := WithTeamRunStartApproval(base)
	derived := context.WithValue(marked, struct{}{}, "derived")

	if !TeamRunStartApproved(marked) {
		t.Fatal("the explicit approval marker should be observable before consumption")
	}
	if !ConsumeTeamRunStartApproval(derived) {
		t.Fatal("first execution should consume the explicit approval marker")
	}
	if TeamRunStartApproved(marked) {
		t.Fatal("a consumed approval marker must no longer be observable")
	}
	if ConsumeTeamRunStartApproval(marked) {
		t.Fatal("the same marker must not authorize a second execution")
	}
	if ConsumeTeamRunStartApproval(base) {
		t.Fatal("the parent context must not carry the child marker")
	}
}
