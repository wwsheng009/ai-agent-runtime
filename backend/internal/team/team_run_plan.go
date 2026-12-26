package team

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

var (
	// ErrTeamRunPlanInvalid means that a Run request cannot be converted into
	// an executable snapshot without weakening the immutable Plan boundary.
	ErrTeamRunPlanInvalid = errors.New("invalid Team Run Plan binding")
	// ErrTeamRunPlanFrozen rejects task-graph replanning inside a product Run.
	// Recovery revises a new draft attempt, never the started Run's snapshot.
	ErrTeamRunPlanFrozen = errors.New("Team Run Plan is frozen; use Run-level replan from a paused or terminal Run to create a new draft attempt")
)

// TeamRunPlanValidationError preserves field-level validation details for a
// Plan-to-Run binding failure. It intentionally uses the same finding shape as
// Team Plan validation so API adapters can expose structured errors without
// parsing an error string.
type TeamRunPlanValidationError struct {
	Findings []TeamPlanFinding
}

func (e *TeamRunPlanValidationError) Error() string {
	if e == nil || len(e.Findings) == 0 {
		return ErrTeamRunPlanInvalid.Error()
	}
	return fmt.Sprintf("%s: %s: %s", ErrTeamRunPlanInvalid,
		e.Findings[0].Path, e.Findings[0].Message)
}

func (e *TeamRunPlanValidationError) Unwrap() error {
	return ErrTeamRunPlanInvalid
}

// teamCompiledPlanContentHash recreates the immutable content envelope used by
// CompileTeamPlanFromTemplate so a damaged Run snapshot cannot pass as a
// compiled Plan.
func teamCompiledPlanContentHash(
	templateRevisionID, templateContentHash string,
	workflow *TeamWorkflowConfig,
	canonicalConfig json.RawMessage,
) (string, error) {
	envelope, err := json.Marshal(struct {
		SchemaVersion       int                 `json:"schema_version"`
		TemplateRevisionID  string              `json:"template_revision_id"`
		TemplateContentHash string              `json:"template_content_hash"`
		Workflow            *TeamWorkflowConfig `json:"workflow"`
		Config              json.RawMessage     `json:"config"`
	}{
		SchemaVersion:       TeamPlanSchemaVersion,
		TemplateRevisionID:  templateRevisionID,
		TemplateContentHash: templateContentHash,
		Workflow:            cloneTeamWorkflowConfig(workflow),
		Config:              canonicalConfig,
	})
	if err != nil {
		return "", fmt.Errorf("encode Team Plan snapshot hash envelope: %w", err)
	}
	return digestTeamResource(envelope), nil
}

// validateCompiledTeamPlanSnapshot validates a Run-scoped compiled Plan. It
// carries the canonical graph, Blueprint provenance and Workflow hash without
// consulting any mutable registry.
func validateCompiledTeamPlanSnapshot(
	templateID string,
	templateVersion int64,
	templateRevisionID string,
	templateContentHash string,
	contentHash string,
	workflow *TeamWorkflowConfig,
	rawConfig json.RawMessage,
) (json.RawMessage, TeamPlanConfig, error) {
	var findings []TeamPlanFinding
	add := func(path, code, message string) {
		findings = append(findings, teamPlanFinding(path, code, message))
	}
	if strings.TrimSpace(templateID) == "" || templateVersion <= 0 {
		add("template", "invalid_template_reference", "must identify an immutable Template revision")
	}
	if strings.TrimSpace(templateRevisionID) == "" {
		add("template_revision_id", "missing_template_revision_id", "must be present")
	}
	if strings.TrimSpace(templateContentHash) == "" {
		add("template_content_hash", "missing_template_content_hash", "must be present")
	}
	if strings.TrimSpace(contentHash) == "" {
		add("content_hash", "missing_content_hash", "must be present")
	}
	if len(findings) > 0 {
		return nil, TeamPlanConfig{}, &TeamPlanValidationError{Findings: findings}
	}

	canonicalConfig, config, planFindings := ValidateTeamPlanJSON(rawConfig)
	if len(planFindings) > 0 {
		return nil, config, &TeamPlanValidationError{Findings: planFindings}
	}
	if !bytes.Equal(bytes.TrimSpace(rawConfig), canonicalConfig) {
		return nil, config, &TeamPlanValidationError{Findings: []TeamPlanFinding{
			teamPlanFinding("config", "non_canonical_snapshot", "must match the canonical immutable Plan configuration"),
		}}
	}
	if workflow == nil {
		return nil, config, &TeamPlanValidationError{Findings: []TeamPlanFinding{
			teamPlanFinding("workflow", "workflow_unresolved", "must contain an embedded Workflow configuration"),
		}}
	}
	workflowRaw, err := json.Marshal(workflow)
	if err != nil {
		return nil, config, fmt.Errorf("encode embedded Team Workflow snapshot: %w", err)
	}
	_, workflowConfig, workflowFindings := ValidateTeamWorkflowJSON(workflowRaw)
	if len(workflowFindings) > 0 {
		return nil, config, teamPlanValidationFromWorkflowFindings(workflowFindings)
	}
	if config.WorkflowKey != workflowConfig.WorkflowKey {
		return nil, config, &TeamPlanValidationError{Findings: []TeamPlanFinding{
			teamPlanFinding("workflow.workflow_key", "workflow_snapshot_mismatch", "Plan workflow_key does not match the embedded Team Template Workflow"),
		}}
	}
	computedHash, err := teamCompiledPlanContentHash(
		templateRevisionID, templateContentHash, &workflowConfig, canonicalConfig,
	)
	if err != nil {
		return nil, config, err
	}
	if computedHash != contentHash {
		return nil, config, &TeamPlanValidationError{Findings: []TeamPlanFinding{
			teamPlanFinding("content_hash", "plan_snapshot_hash_mismatch", "Plan content hash does not match its immutable snapshots"),
		}}
	}
	return canonicalConfig, config, nil
}

func teamPlanConfigToRunConfig(planConfig TeamPlanConfig, runtimeConfig json.RawMessage) (json.RawMessage, error) {
	if len(bytes.TrimSpace(runtimeConfig)) == 0 {
		runtimeConfig = json.RawMessage(`{}`)
	}
	normalizedRuntime, err := NormalizeTeamProductConfigJSON(runtimeConfig, maxTeamTemplateConfigBytes)
	if err != nil {
		return nil, &TeamRunPlanValidationError{Findings: []TeamPlanFinding{
			teamPlanFinding("config", "runtime_config_invalid", err.Error()),
		}}
	}

	var object map[string]json.RawMessage
	if err := json.Unmarshal(normalizedRuntime, &object); err != nil || object == nil {
		return nil, &TeamRunPlanValidationError{Findings: []TeamPlanFinding{
			teamPlanFinding("config", "runtime_config_invalid", "must be a JSON object"),
		}}
	}
	for _, field := range []string{
		"tasks", "dependencies", "gates", "role_assignments", "plan_config",
	} {
		if _, exists := object[field]; exists {
			return nil, &TeamRunPlanValidationError{Findings: []TeamPlanFinding{
				teamPlanFinding("config."+field, "plan_owned_field", "is owned by the pinned Plan and cannot be supplied as a runtime binding"),
			}}
		}
	}

	tasks := make([]teamRunTaskSpec, 0, len(planConfig.Tasks))
	dependencies := make([]teamRunDependencySpec, 0)
	for _, planTask := range planConfig.Tasks {
		taskID := strings.TrimSpace(planTask.ID)
		title := strings.TrimSpace(planTask.TaskKey)
		if title == "" {
			title = taskID
		}
		task := teamRunTaskSpec{
			ID:           taskID,
			Title:        title,
			Goal:         strings.TrimSpace(planTask.Goal),
			TaskSubject:  strings.TrimSpace(planTask.PhaseName),
			Inputs:       nil,
			ReadPaths:    append([]string(nil), planTask.ReadPaths...),
			WritePaths:   append([]string(nil), planTask.WritePaths...),
			Deliverables: append([]string(nil), planTask.Deliverables...),
			Priority:     planTask.Priority,
			Assignee:     strings.TrimSpace(planTask.Assignee),
		}
		if strings.TrimSpace(planTask.Kind) == "review_gate" {
			task.TaskType = "review_gate"
			task.TaskSubject = strings.TrimSpace(planTask.GateKey)
		}
		if acceptance := strings.TrimSpace(planTask.AcceptanceCondition); acceptance != "" {
			task.Constraints = []string{acceptance}
		}
		tasks = append(tasks, task)
		for _, dependency := range planTask.DependsOn {
			dependency = strings.TrimSpace(dependency)
			if dependency == "" {
				continue
			}
			dependencies = append(dependencies, teamRunDependencySpec{
				TaskID:      taskID,
				DependsOnID: dependency,
			})
		}
	}
	taskJSON, err := json.Marshal(tasks)
	if err != nil {
		return nil, fmt.Errorf("encode Team Plan tasks for Run snapshot: %w", err)
	}
	dependencyJSON, err := json.Marshal(dependencies)
	if err != nil {
		return nil, fmt.Errorf("encode Team Plan dependencies for Run snapshot: %w", err)
	}
	object["tasks"] = taskJSON
	object["dependencies"] = dependencyJSON
	executable, err := json.Marshal(object)
	if err != nil {
		return nil, fmt.Errorf("encode executable Team Plan Run config: %w", err)
	}
	return NormalizeTeamProductConfigJSON(executable, maxTeamTemplateConfigBytes)
}

// validateTeamRunPlanSnapshot checks the Plan metadata embedded in a Run
// snapshot without consulting any mutable registry.
func validateTeamRunPlanSnapshot(envelope teamRunSnapshotEnvelope) error {
	source := strings.ToLower(strings.TrimSpace(envelope.PlanSource))
	// A goal-driven draft pins its Template before a Plan exists. Old
	// snapshots without either pin remain readable, including manual Plans.
	if source != TeamRunPlanSourceCompiled && (envelope.TemplateRevisionID != "" || envelope.TemplateContentHash != "") {
		if strings.TrimSpace(envelope.TemplateID) == "" || optionalTeamRunTemplateVersion(envelope.TemplateVersion) <= 0 ||
			strings.TrimSpace(envelope.TemplateRevisionID) == "" {
			return fmt.Errorf("%w: incomplete Team Template revision", ErrTeamRunSnapshotCorrupt)
		}
		blueprint, _, err := validateTeamPlanTemplateContent(envelope.TemplateConfig, envelope.TemplateContentHash)
		if err != nil || (source == "" && blueprint.Workflow != nil) {
			return fmt.Errorf("%w: invalid pinned Team Template snapshot", ErrTeamRunSnapshotCorrupt)
		}
	}
	switch source {
	case TeamRunPlanSourceManual:
		if len(bytes.TrimSpace(envelope.PlanConfig)) == 0 {
			return fmt.Errorf("%w: manual Plan snapshot is empty", ErrTeamRunSnapshotCorrupt)
		}
		canonicalPlanConfig, planConfig, findings := ValidateTeamPlanJSON(envelope.PlanConfig)
		if len(findings) > 0 {
			return fmt.Errorf("%w: invalid run-scoped manual Plan snapshot", ErrTeamRunSnapshotCorrupt)
		}
		if runtimeErr := validateTeamRunPlanMembers(planConfig, envelope); runtimeErr != nil {
			return fmt.Errorf("%w: manual Plan does not match runtime members: %v", ErrTeamRunSnapshotCorrupt, runtimeErr)
		}
		if err := validateTeamRunExecutableConfigAgainstPlan(envelope, planConfig); err != nil {
			return err
		}
		if !bytes.Equal(bytes.TrimSpace(envelope.PlanConfig), canonicalPlanConfig) {
			return fmt.Errorf("%w: manual Plan config is not canonical", ErrTeamRunSnapshotCorrupt)
		}
		if envelope.PlanContentHash != digestTeamResource(canonicalPlanConfig) {
			return fmt.Errorf("%w: manual Plan content hash mismatch", ErrTeamRunSnapshotCorrupt)
		}
		return nil
	case TeamRunPlanSourceCompiled:
		blueprint, _, blueprintErr := validateTeamPlanTemplateContent(
			envelope.TemplateConfig,
			envelope.TemplateContentHash,
		)
		if blueprintErr != nil || blueprint == nil || blueprint.Workflow == nil {
			return fmt.Errorf("%w: invalid compiled Team Template snapshot: %v", ErrTeamRunSnapshotCorrupt, blueprintErr)
		}
		_, planConfig, err := validateCompiledTeamPlanSnapshot(
			envelope.TemplateID,
			optionalTeamRunTemplateVersion(envelope.TemplateVersion),
			envelope.TemplateRevisionID,
			envelope.TemplateContentHash,
			envelope.PlanContentHash,
			blueprint.Workflow,
			envelope.PlanConfig,
		)
		if err != nil {
			return fmt.Errorf("%w: invalid compiled Team Plan snapshot: %v", ErrTeamRunSnapshotCorrupt, err)
		}
		if err := validateTeamRunPlanMembers(planConfig, envelope); err != nil {
			return fmt.Errorf("%w: compiled Plan does not match runtime members: %v", ErrTeamRunSnapshotCorrupt, err)
		}
		return validateTeamRunExecutableConfigAgainstPlan(envelope, planConfig)
	case "":
		if strings.TrimSpace(envelope.PlanContentHash) != "" || len(bytes.TrimSpace(envelope.PlanConfig)) > 0 {
			return fmt.Errorf("%w: snapshot without a Plan source contains Plan metadata", ErrTeamRunSnapshotCorrupt)
		}
		return nil
	default:
		return fmt.Errorf("%w: unsupported Plan source %q", ErrTeamRunSnapshotCorrupt, envelope.PlanSource)
	}
}

func validateTeamRunExecutableConfigAgainstPlan(envelope teamRunSnapshotEnvelope, planConfig TeamPlanConfig) error {
	// The Plan hash protects the canonical Plan-owned configuration, while the
	// Run config also contains request-owned runtime bindings. Rebuild the
	// executable projection from the pinned Plan and the non-Plan portion of
	// the snapshot so a valid Plan hash cannot be paired with altered tasks or
	// dependencies.
	var runConfig map[string]json.RawMessage
	if err := json.Unmarshal(envelope.Config, &runConfig); err != nil || runConfig == nil {
		return fmt.Errorf("%w: executable config is not an object", ErrTeamRunSnapshotCorrupt)
	}
	delete(runConfig, "tasks")
	delete(runConfig, "dependencies")
	delete(runConfig, "gates")
	delete(runConfig, "role_assignments")
	delete(runConfig, "plan_config")
	runtimeConfig, err := json.Marshal(runConfig)
	if err != nil {
		return fmt.Errorf("%w: encode runtime bindings: %v", ErrTeamRunSnapshotCorrupt, err)
	}
	expectedConfig, err := teamPlanConfigToRunConfig(planConfig, runtimeConfig)
	if err != nil {
		return fmt.Errorf("%w: executable config cannot be reconstructed: %v", ErrTeamRunSnapshotCorrupt, err)
	}
	actualConfig, err := NormalizeTeamProductConfigJSON(envelope.Config, maxTeamTemplateConfigBytes)
	if err != nil || !bytes.Equal(actualConfig, expectedConfig) {
		return fmt.Errorf("%w: executable config does not match the pinned Team Plan", ErrTeamRunSnapshotCorrupt)
	}
	return nil
}
