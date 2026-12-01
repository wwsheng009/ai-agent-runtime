package team

// SetTeamRunRouteResolver installs the route resolver used by Product Run
// preflight. The runtime API supplies the same resolver that is injected into
// the legacy Team orchestrator; the Team store only owns the narrow interface.
func (s *SQLiteStore) SetTeamRunRouteResolver(resolver TaskRouteResolver) {
	if s == nil {
		return
	}
	s.routePreviewMu.Lock()
	s.routeResolver = resolver
	s.routePreviewMu.Unlock()
}

func (s *SQLiteStore) teamRunRouteResolver() TaskRouteResolver {
	if s == nil {
		return nil
	}
	s.routePreviewMu.RLock()
	resolver := s.routeResolver
	s.routePreviewMu.RUnlock()
	return resolver
}

// TeamRunRoutePreviewEnabled reports whether Product Run preflight can resolve
// routes for projected tasks. A nil resolver remains a deliberate disabled
// capability for direct store users and compatibility stores.
func (s *SQLiteStore) TeamRunRoutePreviewEnabled() bool {
	return s.teamRunRouteResolver() != nil
}

var _ TeamRunRoutePreviewConfigurer = (*SQLiteStore)(nil)
var _ TeamRunRoutePreviewReporter = (*SQLiteStore)(nil)
