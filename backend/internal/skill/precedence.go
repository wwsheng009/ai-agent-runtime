package skill

import (
	"path/filepath"
	"strings"
)

func skillNameKey(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

type skillDefinition struct {
	name, path, scope string
}

func definitionOf(name, path string, source *SkillSource, meta *CodexSkillMetadata) skillDefinition {
	d := skillDefinition{name: skillNameKey(name), path: path}
	if meta != nil {
		d.scope = meta.Scope
	}
	if source != nil && (d.scope == "" || d.scope == CodexSkillScopeUnknown) {
		d.scope = source.Layer
	}
	return d
}

func skillDefinitionOf(s *Skill) skillDefinition {
	return definitionOf(s.Name, skillIdentityPath(s), s.Source, s.Codex)
}

func summaryDefinitionOf(s *SkillSummary) skillDefinition {
	return definitionOf(s.Name, skillSummaryIdentityPath(s), s.Source, s.Codex)
}

// Loader roots can be configured in any order. "system"/"external" describe
// their position in that list, not whether a root belongs to the user.
type skillPrecedence struct {
	userRoots []codexSkillRootSpec
}

func (p *skillPrecedence) userDefinition(d skillDefinition) bool {
	switch d.scope {
	case CodexSkillScopeUser:
		return true
	case CodexSkillScopeRepo:
		return false
	}
	if p.userRoots == nil {
		p.userRoots = discoverCodexCompatibleSkillRootSpecsInternal("", "", resolveSkillDiscoveryHomeDir(), nil, false)
	}
	path, err := filepath.Abs(d.path)
	if err != nil {
		return false
	}
	for _, root := range p.userRoots {
		if withinSkillRoot(root.Path, path) {
			return true
		}
	}
	return false
}

func withinSkillRoot(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func agentsWorkspace(path string) string {
	for dir := filepath.Dir(path); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if filepath.Base(dir) == "skills" && filepath.Base(filepath.Dir(dir)) == ".agents" {
			return filepath.Dir(filepath.Dir(dir))
		}
	}
	return ""
}

// A newly watched workspace root can be appended after its parent. Otherwise
// keep the existing discovery order (ordered roots, then walkSkillTree BFS).
func (p *skillPrecedence) prefers(next, current skillDefinition) bool {
	user := p.userDefinition(next)
	if user != p.userDefinition(current) {
		return !user
	}
	if user {
		return false
	}
	child, parent := agentsWorkspace(next.path), agentsWorkspace(current.path)
	return child != "" && parent != "" && child != parent && withinSkillRoot(parent, child)
}

// Select before filtering or validating dependencies. A disabled or unavailable
// winner must never expose another definition of the same name.
func effectiveDefinitions[T any](items []*T, identify func(*T) skillDefinition, shadowed func(*T, *T)) []*T {
	var precedence skillPrecedence
	winners := make(map[string]*T, len(items))
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if item == nil {
			continue
		}
		d := identify(item)
		if d.path != "" && seen[d.path] {
			continue
		}
		seen[d.path] = true
		if current := winners[d.name]; current == nil || precedence.prefers(d, identify(current)) {
			winners[d.name] = item
		}
	}
	result := make([]*T, 0, len(winners))
	for _, item := range items {
		if item == nil {
			continue
		}
		d := identify(item)
		winner := winners[d.name]
		if item == winner {
			result = append(result, item)
		} else if shadowed != nil && winner != nil {
			shadowed(item, winner)
		}
	}
	return result
}
