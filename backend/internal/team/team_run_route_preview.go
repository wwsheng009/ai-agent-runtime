package team

// SetTeamRunRouteResolver installs the route resolver used by Product Run
// preflight. The runtime API supplies the same resolver that the task runner
// uses; the Team store only owns the narrow interface.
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
// capability for store instances not wired to a runtime host.
func (s *SQLiteStore) TeamRunRoutePreviewEnabled() bool {
	return s.teamRunRouteResolver() != nil
}

var _ TeamRunRoutePreviewConfigurer = (*SQLiteStore)(nil)
var _ TeamRunRoutePreviewReporter = (*SQLiteStore)(nil)
