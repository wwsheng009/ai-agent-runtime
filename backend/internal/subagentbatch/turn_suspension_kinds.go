package subagentbatch

// ExecutionIDsByKind partitions a record's obligations through the one
// ExecutionIdentity mapping, so no caller re-implements prefix tests.
func (t *TurnSuspension) ExecutionIDsByKind() map[ExecutionKind][]string {
	if t == nil {
		return nil
	}
	obligations := normalizeIDList(t.ObligationIDs)
	if len(obligations) == 0 {
		return nil
	}
	out := make(map[ExecutionKind][]string, 4)
	for _, obligation := range obligations {
		identity, ok := ExecutionIdentityFromObligation(obligation)
		if !ok || identity.DomainRecordID == "" {
			continue
		}
		out[identity.Kind] = append(out[identity.Kind], identity.DomainRecordID)
	}
	return out
}

// ExecutionIDsOfKind returns the domain record ids for one execution kind.
func (t *TurnSuspension) ExecutionIDsOfKind(kind ExecutionKind) []string {
	return t.ExecutionIDsByKind()[kind]
}
