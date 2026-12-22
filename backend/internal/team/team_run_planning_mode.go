package team

import (
	"strings"
)

// TeamRunPlanningContext is the read-only, snapshot-derived context used by a
// Lead planning call. It never exposes sessions or mutable registry state.
type TeamRunPlanningContext struct {
	Mode            string
	Goal            string
	Template        *TeamTemplateConfig
	TemplateID      string
	TemplateVersion *int64
}

// TeamRunPlanningMode returns the planning mode frozen in a Run's Blueprint
// snapshot. Existing Blueprints without an explicit mode remain workflow-mode
// unless they opt into goal_driven.
func TeamRunPlanningMode(run TeamRun) (string, error) {
	envelope, err := decodeTeamRunSnapshotForPromptPreview(run)
	if err != nil {
		return "", err
	}
	blueprint, err := templateConfigFromSnapshot(envelope.TemplateConfig)
	if err != nil {
		return "", err
	}
	if blueprint == nil {
		return TeamTemplatePlanningModeWorkflow, nil
	}
	mode := strings.ToLower(strings.TrimSpace(blueprint.PlanningMode))
	if mode == "" {
		return TeamTemplatePlanningModeWorkflow, nil
	}
	return mode, nil
}

// TeamRunPlanProposalContext returns the frozen roster and planning mode for a
// Run draft. It is read-only and validates the Run snapshot checksum first.
func TeamRunPlanProposalContext(run TeamRun) (*TeamRunPlanningContext, error) {
	envelope, err := decodeTeamRunSnapshotForPromptPreview(run)
	if err != nil {
		return nil, err
	}
	blueprint, err := templateConfigFromSnapshot(envelope.TemplateConfig)
	if err != nil {
		return nil, err
	}
	mode := TeamTemplatePlanningModeWorkflow
	if blueprint != nil && strings.TrimSpace(blueprint.PlanningMode) != "" {
		mode = strings.ToLower(strings.TrimSpace(blueprint.PlanningMode))
	}
	return &TeamRunPlanningContext{
		Mode:            mode,
		Goal:            envelope.Goal,
		Template:        blueprint,
		TemplateID:      envelope.TemplateID,
		TemplateVersion: envelope.TemplateVersion,
	}, nil
}
