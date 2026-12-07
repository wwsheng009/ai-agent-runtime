package supervision

import (
	"context"
	"strings"
)

// RootDigest builds the bounded lifecycle digest for one supervision scope. It
// is the read used by hosts that need to inspect a scope without consuming a
// wake; it has no side effects.
func (s *WakeScheduler) RootDigest(ctx context.Context, rootScopeID, parentSessionID, parentTeamID string) (*Digest, error) {
	if s == nil || s.store == nil {
		return nil, nil
	}
	return BuildDigest(ctx, s.store, DigestRequest{
		RootScopeID:           strings.TrimSpace(rootScopeID),
		TargetParentSessionID: strings.TrimSpace(parentSessionID),
		TargetParentTeamID:    strings.TrimSpace(parentTeamID),
		HostCapabilities:      s.hostCapabilitySnapshot(),
	})
}
