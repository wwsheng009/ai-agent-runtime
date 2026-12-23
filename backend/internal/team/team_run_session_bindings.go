package team

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// SetTeamRunSessionProvisioner installs the host-owned Session creator used by
// StartTeamRun. The setter is intentionally separate from liveness: a host may
// be able to inspect Sessions without being allowed to create them.
func (s *SQLiteStore) SetTeamRunSessionProvisioner(provisioner TeamRunSessionProvisioner) {
	if s == nil {
		return
	}
	s.sessionProvisionMu.Lock()
	s.sessionProvision = provisioner
	s.sessionProvisionMu.Unlock()
}

func (s *SQLiteStore) teamRunSessionProvisioner() TeamRunSessionProvisioner {
	if s == nil {
		return nil
	}
	s.sessionProvisionMu.RLock()
	defer s.sessionProvisionMu.RUnlock()
	return s.sessionProvision
}

// GetTeamRunSessionBindingPlan returns the runtime member slots in the working
// snapshot. It is a read-only surface: unlike Start it never creates a Team or
// a Session and never changes the Run version.
func (s *SQLiteStore) GetTeamRunSessionBindingPlan(
	ctx context.Context,
	ownerID, workspaceID, runID string,
) (*TeamRunSessionBindingPlan, error) {
	ownerID, err := validateTeamResourceOwner(ownerID)
	if err != nil {
		return nil, err
	}
	workspaceID, err = validateTeamResourceWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return nil, fmt.Errorf("%w: run_id is required", ErrTeamResourceInvalid)
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, ErrTeamRunNotFound
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	run, err := loadTeamRun(ctx, db, ownerID, runID)
	if err != nil {
		return nil, err
	}
	if run == nil || run.WorkspaceID != workspaceID {
		return nil, ErrTeamRunNotFound
	}
	slots, err := teamRunSessionSlots(run.Snapshot)
	if err != nil {
		return nil, err
	}
	return &TeamRunSessionBindingPlan{Run: run, Slots: slots}, nil
}

// BindTeamRunSessions writes only empty session_id fields in the working
// snapshot. It uses both the Run version and the snapshot checksum as CAS
// fences, so a stale host cannot silently overwrite a plan edit or another
// binding operation. Replaying the exact bindings is idempotent and does not
// advance the version twice.
func (s *SQLiteStore) BindTeamRunSessions(
	ctx context.Context,
	request TeamRunSessionBindingRequest,
) (*TeamRun, error) {
	ownerID, err := validateTeamResourceOwner(request.OwnerID)
	if err != nil {
		return nil, err
	}
	workspaceID, err := validateTeamResourceWorkspace(request.WorkspaceID)
	if err != nil {
		return nil, err
	}
	runID := strings.TrimSpace(request.RunID)
	if runID == "" || request.ExpectedVersion <= 0 {
		return nil, fmt.Errorf("%w: run_id and positive expected_version are required", ErrTeamResourceInvalid)
	}
	checksum := strings.TrimSpace(request.SnapshotChecksum)
	if checksum == "" {
		return nil, fmt.Errorf("%w: snapshot_checksum is required", ErrTeamResourceInvalid)
	}
	if len(request.Bindings) == 0 {
		return nil, fmt.Errorf("%w: at least one session binding is required", ErrTeamResourceInvalid)
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return nil, err
	}

	var bound *TeamRun
	err = s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		current, err := loadTeamRunTx(ctx, tx, ownerID, runID)
		if err != nil {
			return err
		}
		if current == nil || current.WorkspaceID != workspaceID {
			return ErrTeamRunNotFound
		}
		if !teamRunIsDraft(current) {
			return ErrTeamRunNotEditable
		}
		if current.Version != request.ExpectedVersion {
			return fmt.Errorf("%w: expected %d, current %d", ErrTeamRunVersionConflict, request.ExpectedVersion, current.Version)
		}
		if current.SnapshotChecksum != checksum {
			return fmt.Errorf("%w: snapshot checksum changed while binding Sessions", ErrTeamRunSnapshotCorrupt)
		}

		var envelope teamRunSnapshotEnvelope
		if err := json.Unmarshal(current.Snapshot, &envelope); err != nil {
			return fmt.Errorf("%w: decode working snapshot: %v", ErrTeamRunSnapshotCorrupt, err)
		}
		updated, changed, err := bindTeamRunSessionSlots(envelope, request.Bindings)
		if err != nil {
			return err
		}
		if !changed {
			bound = current
			return nil
		}
		envelope.Config = updated
		encoded, err := json.Marshal(envelope)
		if err != nil {
			return fmt.Errorf("encode Team Run snapshot with Session bindings: %w", err)
		}
		if len(encoded) > maxTeamRunSnapshotBytes {
			return fmt.Errorf("%w: Run snapshot exceeds %d bytes", ErrTeamResourceInvalid, maxTeamRunSnapshotBytes)
		}
		result, err := tx.ExecContext(ctx, `
			UPDATE team_runs
			SET config_snapshot_json = ?, snapshot_checksum = ?, version = version + 1
			WHERE id = ? AND owner_id = ? AND workspace_id = ? AND status = ? AND phase = ?
			  AND started_at IS NULL AND version = ? AND snapshot_checksum = ?
		`, string(encoded), digestTeamResource(encoded), runID, ownerID, workspaceID,
			TeamRunStatusDraft, TeamRunPhaseDraft, request.ExpectedVersion, checksum)
		if err != nil {
			return fmt.Errorf("bind Team Run Session IDs: %w", err)
		}
		affected, _ := result.RowsAffected()
		if affected != 1 {
			return ErrTeamRunVersionConflict
		}
		bound, err = loadTeamRunTx(ctx, tx, ownerID, runID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return bound, nil
}

// prepareTeamRunSessionBindings is deliberately called outside the Start write
// transaction. Session storage and Team SQLite have independent durability
// boundaries; holding a Team transaction open while creating Sessions would
// turn a session-store stall into a locked Team database.
func (s *SQLiteStore) prepareTeamRunSessionBindings(
	ctx context.Context,
	request TeamRunStartRequest,
) (int64, error) {
	provisioner := s.teamRunSessionProvisioner()
	if provisioner == nil {
		return request.ExpectedVersion, nil
	}

	plan, err := s.GetTeamRunSessionBindingPlan(ctx, request.OwnerID, request.WorkspaceID, request.RunID)
	if err != nil {
		return 0, err
	}
	if plan == nil || plan.Run == nil {
		return 0, ErrTeamRunNotFound
	}
	if !teamRunIsDraft(plan.Run) {
		// Let Start own idempotency and invalid-transition handling for an
		// already-started Run. No new Sessions are needed in this state.
		return request.ExpectedVersion, nil
	}
	if plan.Run.Version != request.ExpectedVersion {
		return 0, fmt.Errorf("%w: expected %d, current %d", ErrTeamRunVersionConflict, request.ExpectedVersion, plan.Run.Version)
	}

	bindings := make([]TeamRunSessionBinding, 0)
	createdSessionIDs := make([]string, 0)
	releaseCreated := func() {
		releaseTeamRunSessions(ctx, provisioner, createdSessionIDs)
		createdSessionIDs = nil
	}
	for _, slot := range plan.Slots {
		if strings.TrimSpace(slot.SessionID) != "" {
			continue
		}
		roleSnapshotJSON := ""
		if snapshot, snapshotErr := FrozenTeamRoleSnapshot(RunRecord{
			ExecutionPromptSnapshot: plan.Run.Snapshot,
			ExecutionPromptChecksum: plan.Run.SnapshotChecksum,
		}, slot.MemberKey); snapshotErr != nil {
			return 0, snapshotErr
		} else if snapshot != nil {
			encoded, encodeErr := json.Marshal(snapshot)
			if encodeErr != nil {
				return 0, fmt.Errorf("encode frozen Team role snapshot: %w", encodeErr)
			}
			roleSnapshotJSON = string(encoded)
		}
		sessionID, created, err := provisionTeamRunSession(ctx, provisioner, TeamRunSessionProvisionRequest{
			OwnerID:          plan.Run.OwnerID,
			WorkspaceID:      plan.Run.WorkspaceID,
			RunID:            plan.Run.ID,
			SlotPath:         slot.Path,
			MemberKey:        slot.MemberKey,
			DisplayName:      slot.DisplayName,
			Role:             slot.Role,
			RoleSnapshotJSON: roleSnapshotJSON,
			UserID:           slot.UserID,
			RequestID:        request.RequestID,
		})
		if err != nil {
			releaseCreated()
			return 0, fmt.Errorf("provision Team Run Session for %s: %w", slot.MemberKey, err)
		}
		sessionID = strings.TrimSpace(sessionID)
		if sessionID == "" || len(sessionID) > maxTeamRunSessionIDLength {
			releaseCreated()
			return 0, fmt.Errorf("%w: provisioner returned an invalid session_id for %s", ErrTeamResourceInvalid, slot.MemberKey)
		}
		if created {
			createdSessionIDs = append(createdSessionIDs, sessionID)
		}
		bindings = append(bindings, TeamRunSessionBinding{
			SlotPath:    slot.Path,
			SessionID:   sessionID,
			MemberKey:   slot.MemberKey,
			DisplayName: slot.DisplayName,
			Role:        slot.Role,
		})
	}
	if len(bindings) == 0 {
		return plan.Run.Version, nil
	}
	bound, err := s.BindTeamRunSessions(ctx, TeamRunSessionBindingRequest{
		OwnerID:          plan.Run.OwnerID,
		WorkspaceID:      plan.Run.WorkspaceID,
		RunID:            plan.Run.ID,
		ExpectedVersion:  plan.Run.Version,
		SnapshotChecksum: plan.Run.SnapshotChecksum,
		Bindings:         bindings,
	})
	if err != nil {
		releaseCreated()
		return 0, err
	}
	return bound.Version, nil
}

func provisionTeamRunSession(
	ctx context.Context,
	provisioner TeamRunSessionProvisioner,
	request TeamRunSessionProvisionRequest,
) (string, bool, error) {
	if lifecycle, ok := provisioner.(TeamRunSessionLifecycle); ok && lifecycle != nil {
		result, err := lifecycle.ProvisionTeamRunSessionWithResult(ctx, request)
		return result.SessionID, result.Created, err
	}
	sessionID, err := provisioner.ProvisionTeamRunSession(ctx, request)
	return sessionID, false, err
}

func releaseTeamRunSessions(ctx context.Context, provisioner TeamRunSessionProvisioner, sessionIDs []string) {
	lifecycle, ok := provisioner.(TeamRunSessionLifecycle)
	if !ok || lifecycle == nil {
		return
	}
	for _, sessionID := range sessionIDs {
		if strings.TrimSpace(sessionID) == "" {
			continue
		}
		_ = lifecycle.ReleaseTeamRunSession(ctx, sessionID)
	}
}

const maxTeamRunSessionIDLength = 512

func teamRunSessionSlots(snapshot json.RawMessage) ([]TeamRunSessionSlot, error) {
	var envelope teamRunSnapshotEnvelope
	if err := json.Unmarshal(snapshot, &envelope); err != nil {
		return nil, fmt.Errorf("%w: decode working snapshot: %v", ErrTeamRunSnapshotCorrupt, err)
	}
	return teamRunSessionSlotsFromEnvelope(envelope)
}

func teamRunSessionSlotsFromEnvelope(envelope teamRunSnapshotEnvelope) ([]TeamRunSessionSlot, error) {
	blueprint, err := templateConfigFromSnapshot(envelope.TemplateConfig)
	if err != nil {
		return nil, err
	}
	return teamRunSessionSlotsForTemplateConfig(envelope, blueprint)
}

func teamRunSessionSlotsForTemplateConfig(envelope teamRunSnapshotEnvelope, blueprint *TeamTemplateConfig) ([]TeamRunSessionSlot, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(envelope.Config, &object); err != nil || object == nil {
		return nil, fmt.Errorf("%w: decode runtime Team Run config", ErrTeamRunSnapshotCorrupt)
	}
	if _, err := NormalizeTeamProductConfigJSON(envelope.Config, maxTeamTemplateConfigBytes); err != nil {
		return nil, fmt.Errorf("%w: invalid runtime Team Run config: %v", ErrTeamRunSnapshotCorrupt, err)
	}

	slots := make([]TeamRunSessionSlot, 0)
	if blueprint != nil && firstJSONText(object, "lead_session_id") == "" {
		slots = append(slots, TeamRunSessionSlot{
			Path:        "lead_session_id",
			MemberKey:   "lead",
			DisplayName: "Lead",
			Role:        "lead",
		})
	}
	for _, field := range []string{"members", "teammates"} {
		raw, ok := object[field]
		if !ok || len(raw) == 0 || string(raw) == "null" {
			if field == "members" && blueprint != nil {
				enabledIndex := 0
				for _, member := range blueprint.Members {
					if !member.Enabled {
						continue
					}
					slots = append(slots, TeamRunSessionSlot{
						Path:        fmt.Sprintf("members[%d]", enabledIndex),
						MemberKey:   member.MemberKey,
						DisplayName: member.DisplayName,
						Role:        member.MemberKey,
					})
					enabledIndex++
				}
			}
			continue
		}
		var entries []map[string]json.RawMessage
		if err := json.Unmarshal(raw, &entries); err != nil {
			return nil, fmt.Errorf("%w: %s must be an array", ErrTeamRunSnapshotCorrupt, field)
		}
		for index, entry := range entries {
			slots = append(slots, teamRunSessionSlotFromEntry(field, index, entry))
		}
	}
	if len(envelope.ResolvedMemberBindings) > 0 {
		byMemberKey := make(map[string]TeamRunResolvedMemberBinding, len(envelope.ResolvedMemberBindings))
		for _, binding := range envelope.ResolvedMemberBindings {
			byMemberKey[strings.TrimSpace(binding.MemberKey)] = binding
		}
		for index := range slots {
			if binding, ok := byMemberKey[strings.TrimSpace(slots[index].MemberKey)]; ok {
				slots[index].UserID = strings.TrimSpace(binding.UserID)
				if slots[index].DisplayName == "" {
					slots[index].DisplayName = binding.DisplayName
				}
			}
		}
	}
	return slots, nil
}

// seedTeamRunLeadSession makes the chat session that created a Run the Run's
// lead session when the caller did not provide one. The local chat host only
// supervises teams whose lead session is its own base session; creating a
// separate lead session here would leave the Run active but unscheduled.
func seedTeamRunLeadSession(config json.RawMessage, sourceSessionID string) (json.RawMessage, error) {
	sourceSessionID = strings.TrimSpace(sourceSessionID)
	if sourceSessionID == "" {
		return config, nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(config, &object); err != nil || object == nil {
		return nil, fmt.Errorf("%w: Team Run config must be an object", ErrTeamResourceInvalid)
	}
	if firstJSONText(object, "lead_session_id") != "" {
		return config, nil
	}
	object["lead_session_id"] = json.RawMessage(strconv.Quote(sourceSessionID))
	encoded, err := json.Marshal(object)
	if err != nil {
		return nil, fmt.Errorf("encode Team Run lead session: %w", err)
	}
	normalized, err := NormalizeTeamProductConfigJSON(encoded, maxTeamTemplateConfigBytes)
	if err != nil {
		return nil, err
	}
	return normalized, nil
}

func templateConfigFromSnapshot(raw json.RawMessage) (*TeamTemplateConfig, error) {
	if len(strings.TrimSpace(string(raw))) == 0 || string(raw) == "null" {
		return nil, nil
	}
	blueprint, _, err := TeamTemplateConfigFromJSON(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: decode Team Template for Session provisioning: %v", ErrTeamRunSnapshotCorrupt, err)
	}
	return blueprint, nil
}

func teamRunSessionSlotFromEntry(field string, index int, entry map[string]json.RawMessage) TeamRunSessionSlot {
	id := firstJSONText(entry, "id", "member_key")
	if id == "" {
		id = fmt.Sprintf("member-%d", index+1)
	}
	role := firstJSONText(entry, "role")
	name := firstJSONText(entry, "name", "display_name", "role", "member_key", "id")
	return TeamRunSessionSlot{
		Path:        fmt.Sprintf("%s[%d]", field, index),
		MemberKey:   id,
		DisplayName: name,
		Role:        role,
		SessionID:   firstJSONText(entry, "session_id"),
	}
}

func firstJSONText(values map[string]json.RawMessage, keys ...string) string {
	for _, key := range keys {
		raw, ok := values[key]
		if !ok || len(raw) == 0 {
			continue
		}
		var value string
		if json.Unmarshal(raw, &value) == nil && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// teamRunBindingConfig expands the frozen Template defaults into a private
// copy. Preview and Start must see the same member order, including disabled
// member filtering and the distinction between missing and empty members.
func teamRunBindingConfig(raw json.RawMessage, blueprint *TeamTemplateConfig) (map[string]json.RawMessage, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return nil, fmt.Errorf("%w: decode runtime Team Run config", ErrTeamRunSnapshotCorrupt)
	}
	if blueprint != nil {
		if _, ok := object["members"]; !ok || string(object["members"]) == "null" {
			members := make([]map[string]json.RawMessage, 0, len(blueprint.Members))
			for _, member := range blueprint.Members {
				if !member.Enabled {
					continue
				}
				members = append(members, map[string]json.RawMessage{
					"id":    json.RawMessage(strconv.Quote(member.MemberKey)),
					"name":  json.RawMessage(strconv.Quote(member.DisplayName)),
					"role":  json.RawMessage(strconv.Quote(member.MemberKey)),
					"state": json.RawMessage(strconv.Quote(string(RunWorkerStateIdle))),
				})
			}
			encoded, err := json.Marshal(members)
			if err != nil {
				return nil, fmt.Errorf("encode Team Template Team Run members: %w", err)
			}
			object["members"] = encoded
		} else {
			var members []map[string]json.RawMessage
			if err := json.Unmarshal(object["members"], &members); err != nil {
				return nil, fmt.Errorf("%w: members must be an array", ErrTeamRunSnapshotCorrupt)
			}
			blueprintMembers := make(map[string]TeamTemplateMember, len(blueprint.Members))
			for _, member := range blueprint.Members {
				blueprintMembers[member.MemberKey] = member
			}
			for index, entry := range members {
				if entry == nil {
					entry = make(map[string]json.RawMessage)
					members[index] = entry
				}
				memberKey := firstJSONText(entry, "id", "member_key")
				member, ok := blueprintMembers[memberKey]
				if !ok && index < len(blueprint.Members) {
					member = blueprint.Members[index]
					ok = true
				}
				if !ok {
					continue
				}
				if firstJSONText(entry, "id") == "" {
					entry["id"] = json.RawMessage(strconv.Quote(member.MemberKey))
				}
				if firstJSONText(entry, "name", "display_name") == "" {
					entry["name"] = json.RawMessage(strconv.Quote(member.DisplayName))
				}
				if firstJSONText(entry, "role") == "" {
					entry["role"] = json.RawMessage(strconv.Quote(member.MemberKey))
				}
				if firstJSONText(entry, "state") == "" {
					entry["state"] = json.RawMessage(strconv.Quote(string(RunWorkerStateIdle)))
				}
			}
			encoded, err := json.Marshal(members)
			if err != nil {
				return nil, fmt.Errorf("encode Team Template runtime members: %w", err)
			}
			object["members"] = encoded
		}
		if _, ok := object["lead_session_id"]; !ok {
			object["lead_session_id"] = json.RawMessage(`""`)
		}
	}

	return object, nil
}

func bindTeamRunSessionSlots(envelope teamRunSnapshotEnvelope, bindings []TeamRunSessionBinding) (json.RawMessage, bool, error) {
	blueprint, err := templateConfigFromSnapshot(envelope.TemplateConfig)
	if err != nil {
		return nil, false, err
	}
	object, err := teamRunBindingConfig(envelope.Config, blueprint)
	if err != nil {
		return nil, false, err
	}
	allowed := make(map[string]struct{})
	for _, field := range []string{"members", "teammates"} {
		var entries []map[string]json.RawMessage
		raw := object[field]
		if len(raw) == 0 || string(raw) == "null" {
			continue
		}
		if err := json.Unmarshal(raw, &entries); err != nil {
			return nil, false, fmt.Errorf("%w: %s must be an array", ErrTeamRunSnapshotCorrupt, field)
		}
		for index := range entries {
			allowed[fmt.Sprintf("%s[%d]", field, index)] = struct{}{}
		}
	}
	if _, ok := object["lead_session_id"]; ok {
		allowed["lead_session_id"] = struct{}{}
	}

	byPath := make(map[string]TeamRunSessionBinding, len(bindings))
	for _, binding := range bindings {
		path := strings.TrimSpace(binding.SlotPath)
		sessionID := strings.TrimSpace(binding.SessionID)
		if path == "" || sessionID == "" || len(sessionID) > maxTeamRunSessionIDLength {
			return nil, false, fmt.Errorf("%w: session binding path and session_id are required", ErrTeamResourceInvalid)
		}
		if _, ok := allowed[path]; !ok {
			return nil, false, fmt.Errorf("%w: unknown Team Run session slot %q", ErrTeamResourceInvalid, path)
		}
		if previous, exists := byPath[path]; exists && previous.SessionID != sessionID {
			return nil, false, fmt.Errorf("%w: duplicate Team Run session slot %q", ErrTeamResourceInvalid, path)
		}
		byPath[path] = binding
	}

	changed := false
	for path, binding := range byPath {
		if path == "lead_session_id" {
			current := firstJSONText(object, "lead_session_id")
			if current != "" && current != binding.SessionID {
				return nil, false, fmt.Errorf("%w: Team Run session slot %q is already bound", ErrTeamRunResourceBindingConflict, path)
			}
			if current == binding.SessionID {
				continue
			}
			object[path] = json.RawMessage(strconv.Quote(binding.SessionID))
			changed = true
			continue
		}
		field, index, err := parseTeamRunSessionSlotPath(path)
		if err != nil {
			return nil, false, err
		}
		var entries []map[string]json.RawMessage
		if err := json.Unmarshal(object[field], &entries); err != nil || index < 0 || index >= len(entries) {
			return nil, false, fmt.Errorf("%w: invalid Team Run session slot %q", ErrTeamRunSnapshotCorrupt, path)
		}
		entry := entries[index]
		if entry == nil {
			entry = make(map[string]json.RawMessage)
			entries[index] = entry
		}
		if firstJSONText(entry, "id") == "" && binding.MemberKey != "" {
			entry["id"] = json.RawMessage(strconv.Quote(binding.MemberKey))
		}
		if firstJSONText(entry, "name") == "" && binding.DisplayName != "" {
			entry["name"] = json.RawMessage(strconv.Quote(binding.DisplayName))
		}
		if firstJSONText(entry, "role") == "" && binding.Role != "" {
			entry["role"] = json.RawMessage(strconv.Quote(binding.Role))
		}
		if firstJSONText(entry, "state") == "" {
			entry["state"] = json.RawMessage(strconv.Quote(string(RunWorkerStateIdle)))
		}
		current := firstJSONText(entry, "session_id")
		if current != "" && current != binding.SessionID {
			return nil, false, fmt.Errorf("%w: Team Run session slot %q is already bound", ErrTeamRunResourceBindingConflict, path)
		}
		if current == binding.SessionID {
			continue
		}
		entry["session_id"] = json.RawMessage(strconv.Quote(binding.SessionID))
		encoded, err := json.Marshal(entries)
		if err != nil {
			return nil, false, fmt.Errorf("encode Team Run session slots: %w", err)
		}
		object[field] = encoded
		changed = true
	}
	if !changed {
		return envelope.Config, false, nil
	}
	encoded, err := json.Marshal(object)
	if err != nil {
		return nil, false, fmt.Errorf("encode Team Run config with Session bindings: %w", err)
	}
	normalized, err := NormalizeTeamProductConfigJSON(encoded, maxTeamTemplateConfigBytes)
	if err != nil {
		return nil, false, err
	}
	return normalized, true, nil
}

func parseTeamRunSessionSlotPath(path string) (string, int, error) {
	for _, field := range []string{"members", "teammates"} {
		prefix := field + "["
		if !strings.HasPrefix(path, prefix) || !strings.HasSuffix(path, "]") {
			continue
		}
		index, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(path, prefix), "]"))
		if err != nil || index < 0 {
			break
		}
		return field, index, nil
	}
	return "", 0, fmt.Errorf("%w: invalid Team Run session slot path %q", ErrTeamResourceInvalid, path)
}

var _ TeamRunSessionBindingStore = (*SQLiteStore)(nil)
var _ TeamRunSessionProvisionerConfigurer = (*SQLiteStore)(nil)
