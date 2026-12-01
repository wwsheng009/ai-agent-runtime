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

// teamPlanRevisionContentHash recreates the immutable content envelope used
// by CompileTeamPlanFromBlueprint. Keeping this check at the Run boundary
// prevents a damaged Plan row from being silently copied into a Run snapshot.
func teamPlanRevisionContentHash(revision TeamPlanRevision, canonicalConfig json.RawMessage) (string, error) {
	envelope, err := json.Marshal(struct {
		SchemaVersion        int                                     `json:"schema_version"`
		BlueprintRevisionID  string                                  `json:"blueprint_revision_id"`
		BlueprintContentHash string                                  `json:"blueprint_content_hash"`
		Workflow             *TeamWorkflowResolvedReference          `json:"workflow"`
		ResolvedProfiles     []TeamBlueprintResolvedProfileReference `json:"resolved_profiles"`
		Config               json.RawMessage                         `json:"config"`
	}{
		SchemaVersion:        TeamPlanSchemaVersion,
		BlueprintRevisionID:  revision.BlueprintRevisionID,
		BlueprintContentHash: revision.BlueprintContentHash,
		Workflow:             cloneTeamWorkflowResolvedReference(revision.ResolvedWorkflow),
		ResolvedProfiles:     cloneTeamBlueprintResolvedProfiles(revision.ResolvedProfiles),
		Config:               canonicalConfig,
	})
	if err != nil {
		return "", fmt.Errorf("encode Team Plan snapshot hash envelope: %w", err)
	}
	return digestTeamResource(envelope), nil
}

// validateTeamPlanRevisionForRun validates all immutable pieces needed by a
// Run snapshot and returns the canonical Plan config. The function never
// consults a mutable Blueprint, Profile, or Workflow registry.
func validateTeamPlanRevisionForRun(revision *TeamPlanRevision) (json.RawMessage, TeamPlanConfig, error) {
	if revision == nil {
		return nil, TeamPlanConfig{}, ErrTeamPlanRevisionNotFound
	}

	findings := make([]TeamPlanFinding, 0, 4)
	add := func(path, code, message string) {
		findings = append(findings, teamPlanFinding(path, code, message))
	}
	if revision.SchemaVersion != TeamPlanSchemaVersion {
		add("schema_version", "unsupported_schema_version", "must identify a supported Team Plan revision")
	}
	if !revision.Compiled {
		add("compiled", "plan_not_compiled", "must identify a compiled immutable Plan revision")
	}
	if strings.TrimSpace(revision.ID) == "" {
		add("id", "missing_revision_id", "must identify an immutable Plan revision")
	}
	if strings.TrimSpace(revision.PlanID) == "" {
		add("plan_id", "missing_plan_id", "must identify its parent Plan")
	}
	if revision.Revision <= 0 {
		add("revision", "invalid_revision", "must be positive")
	}
	if strings.TrimSpace(revision.BlueprintDefinitionID) == "" || revision.BlueprintVersion <= 0 {
		add("blueprint", "invalid_blueprint_reference", "must identify an immutable Blueprint revision")
	}
	if strings.TrimSpace(revision.BlueprintRevisionID) == "" {
		add("blueprint_revision_id", "missing_blueprint_revision_id", "must be present")
	}
	if strings.TrimSpace(revision.BlueprintContentHash) == "" {
		add("blueprint_content_hash", "missing_blueprint_content_hash", "must be present")
	}
	if strings.TrimSpace(revision.ContentHash) == "" {
		add("content_hash", "missing_content_hash", "must be present")
	}
	if len(findings) > 0 {
		return nil, TeamPlanConfig{}, &TeamPlanValidationError{Findings: findings}
	}

	canonicalConfig, config, planFindings := ValidateTeamPlanJSON(revision.Config)
	if len(planFindings) > 0 {
		return nil, config, &TeamPlanValidationError{Findings: planFindings}
	}
	if !bytes.Equal(bytes.TrimSpace(revision.Config), canonicalConfig) {
		return nil, config, &TeamPlanValidationError{Findings: []TeamPlanFinding{
			teamPlanFinding("config", "non_canonical_snapshot", "must match the canonical immutable Plan configuration"),
		}}
	}
	if profileFindings := validateResolvedPlanProfiles(revision.ResolvedProfiles); len(profileFindings) > 0 {
		return nil, config, &TeamPlanValidationError{Findings: profileFindings}
	}
	if revision.ResolvedWorkflow == nil {
		return nil, config, &TeamPlanValidationError{Findings: []TeamPlanFinding{
			teamPlanFinding("resolved_workflow", "workflow_unresolved", "must contain a resolved immutable Workflow snapshot"),
		}}
	}
	canonicalWorkflow, workflow, workflowFindings := ValidateTeamWorkflowJSON(revision.ResolvedWorkflow.Config)
	if len(workflowFindings) > 0 {
		return nil, config, teamPlanValidationFromWorkflowFindings(workflowFindings)
	}
	if workflow.WorkflowKey != revision.ResolvedWorkflow.WorkflowKey {
		return nil, config, &TeamPlanValidationError{Findings: []TeamPlanFinding{
			teamPlanFinding("resolved_workflow.workflow_key", "workflow_snapshot_mismatch", "Workflow metadata does not match its immutable configuration"),
		}}
	}
	if digestTeamResource(canonicalWorkflow) != revision.ResolvedWorkflow.ContentHash {
		return nil, config, &TeamPlanValidationError{Findings: []TeamPlanFinding{
			teamPlanFinding("resolved_workflow.content_hash", "workflow_snapshot_hash_mismatch", "Workflow content hash does not match its immutable configuration"),
		}}
	}
	contentHash, err := teamPlanRevisionContentHash(*revision, canonicalConfig)
	if err != nil {
		return nil, config, err
	}
	if contentHash != revision.ContentHash {
		return nil, config, &TeamPlanValidationError{Findings: []TeamPlanFinding{
			teamPlanFinding("content_hash", "plan_snapshot_hash_mismatch", "Plan content hash does not match its immutable snapshots"),
		}}
	}
	return canonicalConfig, config, nil
}

// teamPlanRevisionToRunConfig projects only the executable portion of a
// pinned Plan into the legacy-compatible Team Run config. Runtime bindings
// remain request-owned; the Plan contributes tasks and dependencies.
func teamPlanRevisionToRunConfig(revision TeamPlanRevision, runtimeConfig json.RawMessage) (json.RawMessage, error) {
	_, planConfig, err := validateTeamPlanRevisionForRun(&revision)
	if err != nil {
		return nil, err
	}
	return teamPlanConfigToRunConfig(planConfig, runtimeConfig)
}

func teamPlanConfigToRunConfig(planConfig TeamPlanConfig, runtimeConfig json.RawMessage) (json.RawMessage, error) {
	if len(bytes.TrimSpace(runtimeConfig)) == 0 {
		runtimeConfig = json.RawMessage(`{}`)
	}
	normalizedRuntime, err := NormalizeTeamProductConfigJSON(runtimeConfig, maxTeamDefinitionConfigBytes)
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
		"plan_id", "plan_revision",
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
	return NormalizeTeamProductConfigJSON(executable, maxTeamDefinitionConfigBytes)
}

// validateTeamRunPlanSnapshot checks the pinned metadata embedded in a Run
// snapshot without looking up the mutable Plan registry.
func validateTeamRunPlanSnapshot(envelope teamRunSnapshotEnvelope) error {
	if strings.TrimSpace(envelope.PlanID) == "" {
		if strings.EqualFold(strings.TrimSpace(envelope.PlanSource), TeamRunPlanEditSourceManual) &&
			len(bytes.TrimSpace(envelope.PlanConfig)) > 0 {
			canonicalPlanConfig, planConfig, findings := ValidateTeamPlanJSON(envelope.PlanConfig)
			if len(findings) > 0 {
				return fmt.Errorf("%w: invalid run-scoped manual Plan snapshot", ErrTeamRunSnapshotCorrupt)
			}
			runtimeConfig, runtimeErr := teamRunRuntimeConfigWithoutPlanFields(envelope.Config)
			if runtimeErr != nil {
				return fmt.Errorf("%w: manual Plan runtime config is invalid", ErrTeamRunSnapshotCorrupt)
			}
			if runtimeErr := validateTeamRunPlanAgainstRuntimeConfig(planConfig, runtimeConfig); runtimeErr != nil {
				return fmt.Errorf("%w: manual Plan does not match runtime members: %v", ErrTeamRunSnapshotCorrupt, runtimeErr)
			}
			if err := validateTeamRunExecutableConfigAgainstPlan(envelope, planConfig); err != nil {
				return err
			}
			if !bytes.Equal(bytes.TrimSpace(envelope.PlanConfig), canonicalPlanConfig) {
				return fmt.Errorf("%w: manual Plan config is not canonical", ErrTeamRunSnapshotCorrupt)
			}
			return nil
		}
		if envelope.PlanRevision != 0 ||
			strings.TrimSpace(envelope.PlanRevisionID) != "" ||
			strings.TrimSpace(envelope.PlanContentHash) != "" ||
			strings.TrimSpace(envelope.PlanSource) != "" ||
			strings.TrimSpace(envelope.BlueprintDefinitionID) != "" ||
			envelope.BlueprintVersion != 0 ||
			strings.TrimSpace(envelope.BlueprintRevisionID) != "" ||
			strings.TrimSpace(envelope.BlueprintContentHash) != "" ||
			len(bytes.TrimSpace(envelope.PlanConfig)) > 0 ||
			len(envelope.ResolvedProfiles) > 0 ||
			envelope.ResolvedWorkflow != nil {
			return fmt.Errorf("%w: legacy snapshot contains Plan metadata", ErrTeamRunSnapshotCorrupt)
		}
		return nil
	}
	revision := TeamPlanRevision{
		ID:                    envelope.PlanRevisionID,
		PlanID:                envelope.PlanID,
		Revision:              envelope.PlanRevision,
		SchemaVersion:         TeamPlanSchemaVersion,
		BlueprintDefinitionID: envelope.BlueprintDefinitionID,
		BlueprintVersion:      envelope.BlueprintVersion,
		BlueprintRevisionID:   envelope.BlueprintRevisionID,
		BlueprintContentHash:  envelope.BlueprintContentHash,
		ResolvedProfiles:      envelope.ResolvedProfiles,
		ResolvedWorkflow:      envelope.ResolvedWorkflow,
		Config:                envelope.PlanConfig,
		ContentHash:           envelope.PlanContentHash,
		Compiled:              true,
	}
	canonicalPlanConfig, planConfig, err := validateTeamPlanRevisionForRun(&revision)
	if err != nil {
		return fmt.Errorf("%w: invalid pinned Team Plan snapshot: %v", ErrTeamRunSnapshotCorrupt, err)
	}

	if err := validateTeamRunExecutableConfigAgainstPlan(envelope, planConfig); err != nil {
		return err
	}
	if !bytes.Equal(bytes.TrimSpace(envelope.PlanConfig), canonicalPlanConfig) {
		return fmt.Errorf("%w: Plan config is not canonical", ErrTeamRunSnapshotCorrupt)
	}
	return nil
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
	delete(runConfig, "plan_id")
	delete(runConfig, "plan_revision")
	runtimeConfig, err := json.Marshal(runConfig)
	if err != nil {
		return fmt.Errorf("%w: encode runtime bindings: %v", ErrTeamRunSnapshotCorrupt, err)
	}
	expectedConfig, err := teamPlanConfigToRunConfig(planConfig, runtimeConfig)
	if err != nil {
		return fmt.Errorf("%w: executable config cannot be reconstructed: %v", ErrTeamRunSnapshotCorrupt, err)
	}
	actualConfig, err := NormalizeTeamProductConfigJSON(envelope.Config, maxTeamDefinitionConfigBytes)
	if err != nil || !bytes.Equal(actualConfig, expectedConfig) {
		return fmt.Errorf("%w: executable config does not match the pinned Team Plan", ErrTeamRunSnapshotCorrupt)
	}
	return nil
}
