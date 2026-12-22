package team

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentdef"
)

// This file contains the one-time migration that folds the removed
// TeamProfile registry into embedded Blueprint RoleSpecs. It is not a runtime
// compatibility layer: after migration 47 commits, production reads and writes
// only the embedded role model, and the profile tables/columns are gone.

type migrationResolvedProfile struct {
	MemberKey  string          `json:"member_key"`
	ProfileKey string          `json:"profile_key"`
	Config     json.RawMessage `json:"config"`
}

type migrationProfileReference struct {
	ProfileKey string `json:"profile_key"`
	Version    int64  `json:"version,omitempty"`
}

func migrationTableExistsTx(ctx context.Context, tx *sql.Tx, table string) (bool, error) {
	var name string
	err := tx.QueryRowContext(ctx, `
		SELECT name FROM sqlite_master WHERE type = 'table' AND name = ? LIMIT 1
	`, table).Scan(&name)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return name != "", nil
}

func migrationColumnExistsTx(ctx context.Context, tx *sql.Tx, table, column string) (bool, error) {
	rows, err := tx.QueryContext(ctx, fmt.Sprintf("PRAGMA table_info('%s')", strings.ReplaceAll(table, "'", "''")))
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			cid       int
			name      string
			columnTyp string
			notNull   int
			defaultV  sql.NullString
			primary   int
		)
		if err := rows.Scan(&cid, &name, &columnTyp, &notNull, &defaultV, &primary); err != nil {
			return false, err
		}
		if strings.EqualFold(name, column) {
			return true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	return false, nil
}

func migrationRawJSONString(raw json.RawMessage) string {
	if len(bytes.TrimSpace(raw)) == 0 {
		return ""
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return ""
	}
	return strings.TrimSpace(value)
}

func migrationRawJSONInt64(raw json.RawMessage) int64 {
	if len(bytes.TrimSpace(raw)) == 0 {
		return 0
	}
	var value int64
	if err := json.Unmarshal(raw, &value); err == nil {
		return value
	}
	var floatValue float64
	if err := json.Unmarshal(raw, &floatValue); err == nil {
		return int64(floatValue)
	}
	return 0
}

func migrationIsBlueprintJSON(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return false
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return false
	}
	if _, ok := object["blueprint_key"]; ok {
		return true
	}
	_, ok := object["template_key"]
	return ok
}

// migrationNormalizeTemplateKeyJSON rewrites the pre-migration
// "blueprint_key" field to the single "template_key" field. It is only used
// by the one-time migrations; runtime code accepts only template_key.
func migrationNormalizeTemplateKeyJSON(raw json.RawMessage) json.RawMessage {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return raw
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return raw
	}
	key, ok := object["blueprint_key"]
	if !ok {
		return raw
	}
	if _, exists := object["template_key"]; !exists {
		object["template_key"] = key
	}
	delete(object, "blueprint_key")
	encoded, err := json.Marshal(object)
	if err != nil {
		return raw
	}
	return encoded
}

func migrationProfileKey(raw json.RawMessage) string {
	if len(bytes.TrimSpace(raw)) == 0 {
		return ""
	}
	var ref migrationProfileReference
	if err := json.Unmarshal(raw, &ref); err != nil {
		return ""
	}
	return strings.TrimSpace(ref.ProfileKey)
}

func migrationCollectProfileMemberKeys(raw json.RawMessage, out map[string]string) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return nil
	}
	if _, hasOld := object["blueprint_key"]; !hasOld {
		if _, hasNew := object["template_key"]; !hasNew {
			return nil
		}
	}
	if leadRef, ok := object["lead_profile_ref"]; ok {
		if key := migrationProfileKey(leadRef); key != "" {
			if _, exists := out[key]; !exists {
				out[key] = "lead"
			}
		}
	}
	if membersRaw, ok := object["members"]; ok {
		var members []map[string]json.RawMessage
		if err := json.Unmarshal(membersRaw, &members); err != nil {
			return nil
		}
		for _, member := range members {
			memberKey := ""
			if rawKey, ok := member["member_key"]; ok {
				memberKey = migrationRawJSONString(rawKey)
			}
			refRaw, ok := member["profile_ref"]
			if !ok || memberKey == "" {
				continue
			}
			if profileKey := migrationProfileKey(refRaw); profileKey != "" {
				if _, exists := out[profileKey]; !exists {
					out[profileKey] = memberKey
				}
			}
		}
	}
	return nil
}

func migrationStubRoleSpec(profileKey string) (json.RawMessage, error) {
	name := strings.TrimSpace(profileKey)
	if name == "" {
		name = "Unnamed role"
	}
	if len([]rune(name)) > 128 {
		name = string([]rune(name)[:128])
	}
	return json.Marshal(agentdef.RoleSpec{
		SchemaVersion: agentdef.RoleSpecSchemaVersion,
		Name:          name,
	})
}

func migrationRoleSpecFromConfig(raw json.RawMessage) (json.RawMessage, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return migrationStubRoleSpec("")
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return nil, fmt.Errorf("decode legacy role config: %w", err)
	}
	profileKey := ""
	if keyRaw, ok := object["profile_key"]; ok {
		profileKey = migrationRawJSONString(keyRaw)
		delete(object, "profile_key")
	}
	withoutKey, err := json.Marshal(object)
	if err != nil {
		return nil, err
	}
	var role agentdef.RoleSpec
	if err := json.Unmarshal(withoutKey, &role); err != nil {
		return nil, fmt.Errorf("decode embedded RoleSpec: %w", err)
	}
	if role.SchemaVersion == 0 {
		role.SchemaVersion = agentdef.RoleSpecSchemaVersion
	}
	if strings.TrimSpace(role.Name) == "" && profileKey != "" {
		role.Name = profileKey
	}
	normalized, err := agentdef.NormalizeRoleSpec(role)
	if err != nil {
		return nil, err
	}
	return json.Marshal(normalized)
}

func migrationResolvedMaps(raw json.RawMessage) (map[string]json.RawMessage, map[string]json.RawMessage, error) {
	byMember := make(map[string]json.RawMessage)
	byKey := make(map[string]json.RawMessage)
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return byMember, byKey, nil
	}
	var resolved []migrationResolvedProfile
	if err := json.Unmarshal(raw, &resolved); err != nil {
		return nil, nil, fmt.Errorf("decode legacy resolved profiles: %w", err)
	}
	for _, item := range resolved {
		roleJSON, err := migrationRoleSpecFromConfig(item.Config)
		if err != nil {
			return nil, nil, fmt.Errorf("convert resolved profile %q: %w", item.ProfileKey, err)
		}
		if memberKey := strings.TrimSpace(item.MemberKey); memberKey != "" {
			byMember[memberKey] = roleJSON
		}
		if profileKey := strings.TrimSpace(item.ProfileKey); profileKey != "" {
			byKey[profileKey] = roleJSON
		}
	}
	return byMember, byKey, nil
}

func migrationLookupProfileConfigTx(
	ctx context.Context,
	tx *sql.Tx,
	ownerID, workspaceID, profileKey string,
) (json.RawMessage, error) {
	exists, err := migrationTableExistsTx(ctx, tx, "team_profiles")
	if err != nil || !exists {
		return nil, err
	}
	versionsExist, err := migrationTableExistsTx(ctx, tx, "team_profile_versions")
	if err != nil || !versionsExist {
		return nil, err
	}
	var config string
	err = tx.QueryRowContext(ctx, `
		SELECT pv.config_json
		FROM team_profiles p
		JOIN team_profile_versions pv ON pv.profile_id = p.id
		WHERE p.owner_id = ? AND p.workspace_id = ? AND p.profile_key = ?
		ORDER BY CASE WHEN pv.version = COALESCE(p.published_version, 0) THEN 0 ELSE 1 END,
			pv.version DESC
		LIMIT 1
	`, ownerID, workspaceID, profileKey).Scan(&config)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return json.RawMessage(config), nil
}

func migrationResolveRoleJSON(
	ctx context.Context,
	tx *sql.Tx,
	ownerID, workspaceID, memberKey, profileKey string,
	byMember, byKey map[string]json.RawMessage,
) (json.RawMessage, error) {
	memberKey = strings.TrimSpace(memberKey)
	profileKey = strings.TrimSpace(profileKey)
	if memberKey != "" {
		if roleJSON, ok := byMember[memberKey]; ok {
			return roleJSON, nil
		}
	}
	if profileKey != "" {
		if roleJSON, ok := byKey[profileKey]; ok {
			return roleJSON, nil
		}
		config, err := migrationLookupProfileConfigTx(ctx, tx, ownerID, workspaceID, profileKey)
		if err != nil {
			return nil, err
		}
		if len(bytes.TrimSpace(config)) > 0 {
			return migrationRoleSpecFromConfig(config)
		}
	}
	return migrationStubRoleSpec(profileKey)
}

func migrationConvertBlueprint(
	ctx context.Context,
	tx *sql.Tx,
	ownerID, workspaceID string,
	raw json.RawMessage,
	byMember, byKey map[string]json.RawMessage,
) (json.RawMessage, error) {
	raw = migrationNormalizeTemplateKeyJSON(raw)
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return raw, nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return raw, nil
	}
	if _, ok := object["template_key"]; !ok {
		return raw, nil
	}
	// Workflow registry references were removed before embedded Workflows
	// became the only supported representation. Existing rows may still carry
	// the old workflow_ref; drop it and preserve a runnable migration outcome
	// by switching reference-only Templates to Lead planning when no embedded
	// Workflow is present.
	if _, hadWorkflowRef := object["workflow_ref"]; hadWorkflowRef {
		delete(object, "workflow_ref")
		if _, hasEmbeddedWorkflow := object["workflow"]; !hasEmbeddedWorkflow {
			mode := ""
			if modeRaw, ok := object["planning_mode"]; ok {
				mode = strings.ToLower(strings.TrimSpace(migrationRawJSONString(modeRaw)))
			}
			if mode == "" || mode == TeamTemplatePlanningModeWorkflow {
				object["planning_mode"] = json.RawMessage(`"` + TeamTemplatePlanningModeGoalDriven + `"`)
			}
		}
	}
	if leadRefRaw, ok := object["lead_profile_ref"]; ok {
		profileKey := migrationProfileKey(leadRefRaw)
		roleJSON, err := migrationResolveRoleJSON(ctx, tx, ownerID, workspaceID, "lead", profileKey, byMember, byKey)
		if err != nil {
			return nil, err
		}
		object["lead"] = roleJSON
		delete(object, "lead_profile_ref")
	}
	if membersRaw, ok := object["members"]; ok {
		var members []map[string]json.RawMessage
		if err := json.Unmarshal(membersRaw, &members); err == nil {
			for index := range members {
				memberKey := ""
				if rawKey, ok := members[index]["member_key"]; ok {
					memberKey = migrationRawJSONString(rawKey)
				}
				refRaw, ok := members[index]["profile_ref"]
				if !ok {
					continue
				}
				profileKey := migrationProfileKey(refRaw)
				roleJSON, err := migrationResolveRoleJSON(ctx, tx, ownerID, workspaceID, memberKey, profileKey, byMember, byKey)
				if err != nil {
					return nil, err
				}
				members[index]["role"] = roleJSON
				delete(members[index], "profile_ref")
			}
			encodedMembers, err := json.Marshal(members)
			if err != nil {
				return nil, err
			}
			object["members"] = encodedMembers
		}
	}
	return json.Marshal(object)
}

func migrationCanonicalizeBlueprint(raw json.RawMessage, strict bool) (json.RawMessage, error) {
	raw = migrationNormalizeTemplateKeyJSON(raw)
	if !migrationIsBlueprintJSON(raw) {
		return raw, nil
	}
	canonical, _, findings := ValidateTeamTemplateConfig(raw)
	if len(findings) > 0 {
		if strict {
			return nil, &TeamTemplateValidationError{Findings: findings}
		}
		return raw, nil
	}
	return canonical, nil
}

// migrationBlueprintRuntimeConfig rewrites a legacy goal-driven Run config that
// was persisted as a full Blueprint JSON document into the runtime-only config
// shape consumed by teamRunStartConfig. Runtime session bindings (id, name,
// role, session_id, state, capabilities) are preserved; Blueprint-only fields
// and embedded RoleSpec objects are dropped so the migrated snapshot stays
// decodable by the runtime model.
func migrationBlueprintRuntimeConfig(raw, blueprintRaw json.RawMessage) (json.RawMessage, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return nil, fmt.Errorf("decode legacy Blueprint Run config: %w", err)
	}
	var templateConfig *TeamTemplateConfig
	if parsed, _, err := TeamTemplateConfigFromJSON(migrationNormalizeTemplateKeyJSON(blueprintRaw)); err == nil {
		templateConfig = parsed
	}
	runtime := make(map[string]json.RawMessage)
	for _, key := range []string{
		"strategy", "lead_session_id", "instructions",
		"max_teammates", "max_writers", "routing_override",
		"tasks", "dependencies", "policy", "preferences",
	} {
		if value, ok := object[key]; ok {
			runtime[key] = value
		}
	}

	var entries []map[string]json.RawMessage
	membersRaw, hasMembers := object["members"]
	if hasMembers && len(bytes.TrimSpace(membersRaw)) > 0 && !bytes.Equal(bytes.TrimSpace(membersRaw), []byte("null")) {
		if err := json.Unmarshal(membersRaw, &entries); err != nil {
			return nil, fmt.Errorf("decode legacy Blueprint Run members: %w", err)
		}
	}
	if len(entries) == 0 && templateConfig != nil {
		for _, member := range templateConfig.Members {
			if !member.Enabled {
				continue
			}
			entries = append(entries, map[string]json.RawMessage{
				"member_key":   json.RawMessage(strconv.Quote(member.MemberKey)),
				"display_name": json.RawMessage(strconv.Quote(member.DisplayName)),
			})
		}
	}
	runtimeMembers := make([]map[string]json.RawMessage, 0, len(entries))
	for index, entry := range entries {
		memberKey := firstJSONText(entry, "member_key")
		var templateMember *TeamTemplateMember
		if templateConfig != nil {
			for i := range templateConfig.Members {
				if memberKey != "" {
					if templateConfig.Members[i].MemberKey == memberKey {
						templateMember = &templateConfig.Members[i]
						break
					}
				} else if i == index {
					templateMember = &templateConfig.Members[i]
					break
				}
			}
		}
		id := firstJSONText(entry, "id")
		if id == "" {
			id = memberKey
		}
		if id == "" && templateMember != nil {
			id = templateMember.MemberKey
		}
		if id == "" {
			id = fmt.Sprintf("member-%d", index+1)
		}
		name := firstJSONText(entry, "name")
		if name == "" {
			name = firstJSONText(entry, "display_name")
		}
		if name == "" && templateMember != nil {
			name = templateMember.DisplayName
		}
		roleName := firstJSONText(entry, "role")
		if roleName == "" {
			roleName = id
		}
		runtimeMember := map[string]json.RawMessage{
			"id":   json.RawMessage(strconv.Quote(id)),
			"name": json.RawMessage(strconv.Quote(name)),
			"role": json.RawMessage(strconv.Quote(roleName)),
		}
		for _, key := range []string{"session_id", "state", "capabilities"} {
			if value, ok := entry[key]; ok {
				runtimeMember[key] = value
			}
		}
		runtimeMembers = append(runtimeMembers, runtimeMember)
	}
	encodedMembers, err := json.Marshal(runtimeMembers)
	if err != nil {
		return nil, err
	}
	runtime["members"] = encodedMembers
	return json.Marshal(runtime)
}

func migrationConvertDefinitions(
	ctx context.Context,
	tx *sql.Tx,
	profileToMember map[string]string,
) error {
	exists, err := migrationTableExistsTx(ctx, tx, "team_definitions")
	if err != nil || !exists {
		return err
	}
	type definitionRow struct {
		id, ownerID, workspaceID, config string
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT id, owner_id, workspace_id, config_json FROM team_definitions
	`)
	if err != nil {
		return err
	}
	items := make([]definitionRow, 0)
	for rows.Next() {
		var item definitionRow
		if err := rows.Scan(&item.id, &item.ownerID, &item.workspaceID, &item.config); err != nil {
			_ = rows.Close()
			return err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	for _, item := range items {
		raw := json.RawMessage(item.config)
		if err := migrationCollectProfileMemberKeys(raw, profileToMember); err != nil {
			return err
		}
		converted, err := migrationConvertBlueprint(ctx, tx, item.ownerID, item.workspaceID, raw, nil, nil)
		if err != nil {
			return fmt.Errorf("convert Team Template %s: %w", item.id, err)
		}
		// Drafts may already be invalid; convert what can be converted and let
		// normal validation report problems when the user edits them.
		if canonical, err := migrationCanonicalizeBlueprint(converted, false); err == nil {
			converted = canonical
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE team_definitions SET config_json = ? WHERE id = ?
		`, string(converted), item.id); err != nil {
			return fmt.Errorf("update Team Template %s: %w", item.id, err)
		}
	}
	return nil
}

func migrationConvertDefinitionVersions(
	ctx context.Context,
	tx *sql.Tx,
	profileToMember map[string]string,
	hashByRevisionID map[string]string,
	hashByDefVer map[string]string,
) error {
	exists, err := migrationTableExistsTx(ctx, tx, "team_definition_versions")
	if err != nil || !exists {
		return err
	}
	hasResolved, err := migrationColumnExistsTx(ctx, tx, "team_definition_versions", "resolved_profiles_json")
	if err != nil {
		return err
	}
	query := `
		SELECT id, owner_id, workspace_id, definition_id, version, config_json`
	if hasResolved {
		query += `, COALESCE(resolved_profiles_json, '[]')`
	} else {
		query += `, '[]'`
	}
	query += ` FROM team_definition_versions`
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	type versionRow struct {
		id, ownerID, workspaceID, definitionID, config, resolved string
		version                                                  int64
	}
	items := make([]versionRow, 0)
	for rows.Next() {
		var item versionRow
		if err := rows.Scan(&item.id, &item.ownerID, &item.workspaceID, &item.definitionID, &item.version, &item.config, &item.resolved); err != nil {
			_ = rows.Close()
			return err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	// Published Template revisions are immutable at runtime, but this one-time
	// data migration has to rewrite their legacy profile references into
	// embedded RoleSpecs. Lift the guard triggers inside the migration
	// transaction and restore them once the rewrite completes.
	if _, err := tx.ExecContext(ctx, `
		DROP TRIGGER IF EXISTS team_definition_versions_immutable_update;
		DROP TRIGGER IF EXISTS team_definition_versions_immutable_delete;
	`); err != nil {
		return fmt.Errorf("lift Team Template version immutability guards: %w", err)
	}

	for _, item := range items {
		raw := json.RawMessage(item.config)
		if err := migrationCollectProfileMemberKeys(raw, profileToMember); err != nil {
			return err
		}
		byMember, byKey, err := migrationResolvedMaps(json.RawMessage(item.resolved))
		if err != nil {
			return fmt.Errorf("convert resolved profiles for Team Template version %s: %w", item.id, err)
		}
		converted, err := migrationConvertBlueprint(ctx, tx, item.ownerID, item.workspaceID, raw, byMember, byKey)
		if err != nil {
			return fmt.Errorf("convert Team Template version %s: %w", item.id, err)
		}
		canonical, err := migrationCanonicalizeBlueprint(converted, true)
		if err != nil {
			return fmt.Errorf("validate migrated Team Template version %s: %w", item.id, err)
		}
		converted = canonical
		contentHash := digestTeamResource(converted)
		if _, err := tx.ExecContext(ctx, `
			UPDATE team_definition_versions
			SET config_json = ?, content_hash = ?
			WHERE id = ?
		`, string(converted), contentHash, item.id); err != nil {
			return fmt.Errorf("update Team Template version %s: %w", item.id, err)
		}
		hashByRevisionID[item.id] = contentHash
		hashByDefVer[fmt.Sprintf("%s:%d", item.definitionID, item.version)] = contentHash
	}
	if _, err := tx.ExecContext(ctx, `
		CREATE TRIGGER IF NOT EXISTS team_definition_versions_immutable_update
		BEFORE UPDATE ON team_definition_versions
		BEGIN
			SELECT RAISE(ABORT, 'team definition versions are immutable');
		END;
		CREATE TRIGGER IF NOT EXISTS team_definition_versions_immutable_delete
		BEFORE DELETE ON team_definition_versions
		BEGIN
			SELECT RAISE(ABORT, 'team definition versions are immutable');
		END;
	`); err != nil {
		return fmt.Errorf("restore Team Template version immutability guards: %w", err)
	}
	return nil
}

func migrationStripProfileFieldsFromSettings(raw json.RawMessage) json.RawMessage {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return raw
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return raw
	}
	if membersRaw, ok := object["members"]; ok {
		var members []map[string]json.RawMessage
		if err := json.Unmarshal(membersRaw, &members); err == nil {
			for index := range members {
				delete(members[index], "profile_key")
				delete(members[index], "profile_version")
			}
			if encoded, err := json.Marshal(members); err == nil {
				object["members"] = encoded
			}
		}
	}
	encoded, err := json.Marshal(object)
	if err != nil {
		return raw
	}
	return encoded
}

func migrationConvertRunSnapshot(
	ctx context.Context,
	tx *sql.Tx,
	ownerID, workspaceID string,
	raw json.RawMessage,
	hashByRevisionID map[string]string,
	hashByDefVer map[string]string,
) (json.RawMessage, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	var snapshot map[string]json.RawMessage
	if err := json.Unmarshal(raw, &snapshot); err != nil || snapshot == nil {
		return nil, fmt.Errorf("decode Team Run snapshot: %w", err)
	}
	byMember, byKey, err := migrationResolvedMaps(snapshot["resolved_profiles"])
	if err != nil {
		return nil, fmt.Errorf("decode resolved profiles in Team Run snapshot: %w", err)
	}
	templateConfigRaw := snapshot["blueprint_config"]
	if len(bytes.TrimSpace(templateConfigRaw)) == 0 {
		templateConfigRaw = snapshot["template_config"]
	}
	if len(bytes.TrimSpace(templateConfigRaw)) > 0 && !bytes.Equal(bytes.TrimSpace(templateConfigRaw), []byte("null")) {
		converted, err := migrationConvertBlueprint(ctx, tx, ownerID, workspaceID, templateConfigRaw, byMember, byKey)
		if err != nil {
			return nil, err
		}
		if canonical, err := migrationCanonicalizeBlueprint(converted, false); err == nil {
			converted = canonical
		}
		templateConfigRaw = converted
		snapshot["template_config"] = converted
	}
	delete(snapshot, "blueprint_config")
	if cfgRaw, ok := snapshot["config"]; ok && migrationIsBlueprintJSON(cfgRaw) {
		if len(bytes.TrimSpace(templateConfigRaw)) == 0 || !migrationIsBlueprintJSON(templateConfigRaw) {
			converted, err := migrationConvertBlueprint(ctx, tx, ownerID, workspaceID, cfgRaw, byMember, byKey)
			if err != nil {
				return nil, err
			}
			if canonical, err := migrationCanonicalizeBlueprint(converted, false); err == nil {
				converted = canonical
			}
			templateConfigRaw = converted
			snapshot["template_config"] = converted
		}
		runtimeConfig, err := migrationBlueprintRuntimeConfig(cfgRaw, templateConfigRaw)
		if err != nil {
			return nil, err
		}
		snapshot["config"] = runtimeConfig
	}
	delete(snapshot, "resolved_profiles")
	delete(snapshot, "resolved_workflow")

	templateID := migrationRawJSONString(snapshot["definition_id"])
	if templateID == "" {
		templateID = migrationRawJSONString(snapshot["blueprint_definition_id"])
	}
	if templateID == "" {
		templateID = migrationRawJSONString(snapshot["template_id"])
	}
	templateVersion := migrationRawJSONInt64(snapshot["definition_version"])
	if templateVersion == 0 {
		templateVersion = migrationRawJSONInt64(snapshot["blueprint_version"])
	}
	if templateVersion == 0 {
		templateVersion = migrationRawJSONInt64(snapshot["template_version"])
	}
	templateRevisionID := migrationRawJSONString(snapshot["blueprint_revision_id"])
	if templateRevisionID == "" {
		templateRevisionID = migrationRawJSONString(snapshot["template_revision_id"])
	}
	templateContentHash := migrationRawJSONString(snapshot["blueprint_content_hash"])
	if templateContentHash == "" {
		templateContentHash = migrationRawJSONString(snapshot["template_content_hash"])
	}
	// Only Plan-backed snapshots carry frozen Template revision metadata.
	// Goal-driven drafts keep the Template in TemplateConfig without setting
	// Plan metadata, so injecting template_content_hash there would make the
	// snapshot fail the Plan snapshot validation.
	hasRevisionMetadata := flagHasKey(snapshot, "blueprint_definition_id") ||
		flagHasKey(snapshot, "blueprint_version") ||
		flagHasKey(snapshot, "blueprint_revision_id") ||
		flagHasKey(snapshot, "blueprint_content_hash") ||
		flagHasKey(snapshot, "template_revision_id") ||
		flagHasKey(snapshot, "template_content_hash")
	if hasRevisionMetadata && templateID != "" && templateVersion > 0 {
		if hash, ok := hashByDefVer[fmt.Sprintf("%s:%d", templateID, templateVersion)]; ok {
			templateContentHash = hash
		}
	}
	if hasRevisionMetadata && templateRevisionID != "" && templateContentHash == "" {
		if hash, ok := hashByRevisionID[templateRevisionID]; ok {
			templateContentHash = hash
		}
	}
	for _, key := range []string{
		"definition_id", "definition_version", "blueprint_definition_id", "blueprint_version",
		"blueprint_revision_id", "blueprint_content_hash", "template_revision_id", "template_content_hash",
	} {
		delete(snapshot, key)
	}
	delete(snapshot, "template_id")
	if templateID != "" {
		snapshot["template_id"] = json.RawMessage(strconv.Quote(templateID))
	}
	delete(snapshot, "template_version")
	if templateVersion > 0 {
		snapshot["template_version"] = json.RawMessage(strconv.FormatInt(templateVersion, 10))
	}
	if templateRevisionID != "" {
		snapshot["template_revision_id"] = json.RawMessage(strconv.Quote(templateRevisionID))
	}
	if templateContentHash != "" {
		snapshot["template_content_hash"] = json.RawMessage(strconv.Quote(templateContentHash))
	}

	planSource := strings.ToLower(migrationRawJSONString(snapshot["plan_source"]))
	if planRaw, ok := snapshot["plan_config"]; ok && len(bytes.TrimSpace(planRaw)) > 0 && !bytes.Equal(bytes.TrimSpace(planRaw), []byte("null")) {
		planRaw = migrationNormalizeTemplateKeyJSON(planRaw)
		canonicalPlan, _, findings := ValidateTeamPlanJSON(planRaw)
		if len(findings) == 0 {
			snapshot["plan_config"] = canonicalPlan
			switch planSource {
			case TeamRunPlanSourceManual:
				snapshot["plan_content_hash"] = json.RawMessage(strconv.Quote(digestTeamResource(canonicalPlan)))
			case TeamRunPlanSourceCompiled:
				var workflow *TeamWorkflowConfig
				if rawTemplateConfig, ok := snapshot["template_config"]; ok {
					if templateConfig, _, err := TeamTemplateConfigFromJSON(rawTemplateConfig); err == nil && templateConfig != nil {
						workflow = templateConfig.Workflow
					}
				}
				if workflow != nil && templateRevisionID != "" && templateContentHash != "" {
					planHash, err := teamCompiledPlanContentHash(templateRevisionID, templateContentHash, workflow, canonicalPlan)
					if err != nil {
						return nil, err
					}
					snapshot["plan_content_hash"] = json.RawMessage(strconv.Quote(planHash))
				}
			}
		}
	}

	// Rebuild the derived effective settings without profile fields.
	rebuiltSettings := false
	if rawTemplateConfig, ok := snapshot["template_config"]; ok && migrationIsBlueprintJSON(rawTemplateConfig) {
		if templateConfig, _, err := TeamTemplateConfigFromJSON(rawTemplateConfig); err == nil && templateConfig != nil {
			if settings, err := BuildTeamRunEffectiveSettings(TeamRunEffectiveSettingsInput{
				Template: templateConfig,
				Config:   snapshot["config"],
			}); err == nil {
				encodedSettings, err := json.Marshal(settings)
				if err == nil {
					snapshot["effective_settings"] = encodedSettings
					snapshot["effective_settings_hash"] = json.RawMessage(strconv.Quote(EffectiveTeamRunSettingsHash(settings)))
					rebuiltSettings = true
				}
			}
		}
	}
	if !rebuiltSettings {
		if rawSettings, ok := snapshot["effective_settings"]; ok {
			snapshot["effective_settings"] = migrationStripProfileFieldsFromSettings(rawSettings)
		}
	}

	snapshot["schema_version"] = json.RawMessage(strconv.Itoa(TeamRunSnapshotSchemaVersion))
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		return nil, err
	}
	return encoded, nil
}

func flagHasKey(values map[string]json.RawMessage, key string) bool {
	_, ok := values[key]
	return ok
}

func migrationConvertRunSnapshots(
	ctx context.Context,
	tx *sql.Tx,
	hashByRevisionID map[string]string,
	hashByDefVer map[string]string,
) (map[string]json.RawMessage, error) {
	exists, err := migrationTableExistsTx(ctx, tx, "team_runs")
	if err != nil || !exists {
		return map[string]json.RawMessage{}, err
	}
	hasSnapshotVersion, err := migrationColumnExistsTx(ctx, tx, "team_runs", "snapshot_schema_version")
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, owner_id, workspace_id, config_snapshot_json FROM team_runs`)
	if err != nil {
		return nil, err
	}
	type runRow struct {
		id, ownerID, workspaceID, snapshot string
	}
	items := make([]runRow, 0)
	for rows.Next() {
		var item runRow
		if err := rows.Scan(&item.id, &item.ownerID, &item.workspaceID, &item.snapshot); err != nil {
			_ = rows.Close()
			return nil, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()

	snapshots := make(map[string]json.RawMessage, len(items))
	for _, item := range items {
		converted, err := migrationConvertRunSnapshot(
			ctx, tx, item.ownerID, item.workspaceID, json.RawMessage(item.snapshot),
			hashByRevisionID, hashByDefVer,
		)
		if err != nil {
			return nil, fmt.Errorf("convert Team Run snapshot %s: %w", item.id, err)
		}
		checksum := digestTeamResource(converted)
		query := `UPDATE team_runs SET config_snapshot_json = ?, snapshot_checksum = ?`
		args := []interface{}{string(converted), checksum}
		if hasSnapshotVersion {
			query += `, snapshot_schema_version = ?`
			args = append(args, TeamRunSnapshotSchemaVersion)
		}
		query += ` WHERE id = ?`
		args = append(args, item.id)
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return nil, fmt.Errorf("update Team Run snapshot %s: %w", item.id, err)
		}
		snapshots[item.id] = converted
	}
	return snapshots, nil
}

func migrationRenameColumnIfExists(ctx context.Context, tx *sql.Tx, table, oldColumn, newColumn string) error {
	tableExists, err := migrationTableExistsTx(ctx, tx, table)
	if err != nil || !tableExists {
		return err
	}
	oldExists, err := migrationColumnExistsTx(ctx, tx, table, oldColumn)
	if err != nil || !oldExists {
		return err
	}
	newExists, err := migrationColumnExistsTx(ctx, tx, table, newColumn)
	if err != nil || newExists {
		return err
	}
	_, err = tx.ExecContext(ctx, fmt.Sprintf(
		`ALTER TABLE %s RENAME COLUMN %s TO %s`, table, oldColumn, newColumn,
	))
	if err != nil {
		return fmt.Errorf("rename %s.%s to %s: %w", table, oldColumn, newColumn, err)
	}
	return nil
}

func migrationUpdateBindingMemberKeys(ctx context.Context, tx *sql.Tx, profileToMember map[string]string) error {
	tableExists, err := migrationTableExistsTx(ctx, tx, "team_member_bindings")
	if err != nil || !tableExists {
		return err
	}
	columnExists, err := migrationColumnExistsTx(ctx, tx, "team_member_bindings", "member_key")
	if err != nil || !columnExists {
		return err
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT id, workspace_id, user_id, member_key FROM team_member_bindings
	`)
	if err != nil {
		return err
	}
	type bindingRow struct {
		id, workspaceID, userID, memberKey string
	}
	items := make([]bindingRow, 0)
	for rows.Next() {
		var item bindingRow
		if err := rows.Scan(&item.id, &item.workspaceID, &item.userID, &item.memberKey); err != nil {
			_ = rows.Close()
			return err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	occupied := make(map[string]string, len(items))
	keyOf := func(workspaceID, userID, memberKey string) string {
		return workspaceID + "\x00" + userID + "\x00" + memberKey
	}
	for _, item := range items {
		occupied[keyOf(item.workspaceID, item.userID, item.memberKey)] = item.id
	}
	for _, item := range items {
		target := strings.TrimSpace(profileToMember[item.memberKey])
		if target == "" || target == item.memberKey {
			continue
		}
		if owner, exists := occupied[keyOf(item.workspaceID, item.userID, target)]; exists && owner != item.id {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE team_member_bindings SET member_key = ? WHERE id = ?
		`, target, item.id); err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "constraint") {
				continue
			}
			return fmt.Errorf("update Team member binding %s member key: %w", item.id, err)
		}
		delete(occupied, keyOf(item.workspaceID, item.userID, item.memberKey))
		occupied[keyOf(item.workspaceID, item.userID, target)] = item.id
	}
	return nil
}

func migrationUpdateTeammateMemberKeys(
	ctx context.Context,
	tx *sql.Tx,
	runSnapshots map[string]json.RawMessage,
) error {
	teammatesExist, err := migrationTableExistsTx(ctx, tx, "teammates")
	if err != nil || !teammatesExist {
		return err
	}
	memberKeyExists, err := migrationColumnExistsTx(ctx, tx, "teammates", "member_key")
	if err != nil || !memberKeyExists {
		return err
	}
	teamsExist, err := migrationTableExistsTx(ctx, tx, "teams")
	if err != nil || !teamsExist {
		return err
	}
	teamRows, err := tx.QueryContext(ctx, `SELECT id FROM teams WHERE id LIKE 'teamrun_%'`)
	if err != nil {
		return err
	}
	teamIDs := make([]string, 0)
	for teamRows.Next() {
		var teamID string
		if err := teamRows.Scan(&teamID); err != nil {
			_ = teamRows.Close()
			return err
		}
		teamIDs = append(teamIDs, teamID)
	}
	if err := teamRows.Err(); err != nil {
		_ = teamRows.Close()
		return err
	}
	_ = teamRows.Close()

	for _, teamID := range teamIDs {
		runID := strings.TrimPrefix(teamID, "teamrun_")
		snapshot, ok := runSnapshots[runID]
		if !ok {
			continue
		}
		var envelope teamRunSnapshotEnvelope
		if err := json.Unmarshal(snapshot, &envelope); err != nil {
			continue
		}
		config, err := decodeTeamRunStartConfig(envelope.Config)
		if err != nil {
			continue
		}
		specs := teamRunMemberSpecs(config, envelope)
		projectedToMember := make(map[string]string, len(specs))
		for index, spec := range specs {
			rawID := strings.TrimSpace(spec.ID)
			if rawID == "" {
				rawID = fmt.Sprintf("member-%d", index+1)
			}
			projected := deterministicTeamRunProjectionID("mate_", runID, rawID, index)
			projectedToMember[projected] = rawID
		}
		if len(projectedToMember) == 0 {
			continue
		}
		mateRows, err := tx.QueryContext(ctx, `SELECT id FROM teammates WHERE team_id = ?`, teamID)
		if err != nil {
			return err
		}
		mateIDs := make([]string, 0)
		for mateRows.Next() {
			var mateID string
			if err := mateRows.Scan(&mateID); err != nil {
				_ = mateRows.Close()
				return err
			}
			mateIDs = append(mateIDs, mateID)
		}
		if err := mateRows.Err(); err != nil {
			_ = mateRows.Close()
			return err
		}
		_ = mateRows.Close()
		for _, mateID := range mateIDs {
			memberKey, ok := projectedToMember[mateID]
			if !ok || strings.TrimSpace(memberKey) == "" {
				continue
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE teammates SET member_key = ? WHERE team_id = ? AND id = ?
			`, memberKey, teamID, mateID); err != nil {
				return fmt.Errorf("update teammate %s member key: %w", mateID, err)
			}
		}
	}
	return nil
}

func migrationDropLegacyProfileSchema(ctx context.Context, tx *sql.Tx) error {
	if exists, err := migrationTableExistsTx(ctx, tx, "team_definition_versions"); err != nil {
		return err
	} else if exists {
		hasResolved, err := migrationColumnExistsTx(ctx, tx, "team_definition_versions", "resolved_profiles_json")
		if err != nil {
			return err
		}
		if hasResolved {
			if _, err := tx.ExecContext(ctx, `ALTER TABLE team_definition_versions DROP COLUMN resolved_profiles_json`); err != nil {
				return fmt.Errorf("drop resolved_profiles_json: %w", err)
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `
		DROP TRIGGER IF EXISTS team_profile_versions_immutable_update;
		DROP TRIGGER IF EXISTS team_profile_versions_immutable_delete;
		DROP TABLE IF EXISTS team_profile_versions;
		DROP TABLE IF EXISTS team_profiles;
	`); err != nil {
		return fmt.Errorf("drop legacy profile registry tables: %w", err)
	}
	if bindingsExist, err := migrationTableExistsTx(ctx, tx, "team_member_bindings"); err != nil {
		return err
	} else if bindingsExist {
		if _, err := tx.ExecContext(ctx, `
			DROP INDEX IF EXISTS idx_team_member_bindings_workspace_profile;
			CREATE INDEX IF NOT EXISTS idx_team_member_bindings_workspace_member
			ON team_member_bindings(workspace_id, member_key, enabled, display_name);
		`); err != nil {
			return fmt.Errorf("rebuild Team member binding index: %w", err)
		}
	}
	return nil
}

// migrateTeamEmbeddedRoles is migration 47: it rewrites persisted Blueprints
// and Run snapshots from profile references to embedded RoleSpecs, adapts
// teammate/member-binding identifiers, and drops the TeamProfile registry
// schema in the same transaction.
func migrateTeamEmbeddedRoles(ctx context.Context, tx *sql.Tx) error {
	profileToMember := make(map[string]string)
	hashByRevisionID := make(map[string]string)
	hashByDefVer := make(map[string]string)

	if err := migrationConvertDefinitions(ctx, tx, profileToMember); err != nil {
		return err
	}
	if err := migrationConvertDefinitionVersions(ctx, tx, profileToMember, hashByRevisionID, hashByDefVer); err != nil {
		return err
	}
	runSnapshots, err := migrationConvertRunSnapshots(ctx, tx, hashByRevisionID, hashByDefVer)
	if err != nil {
		return err
	}
	if err := migrationRenameColumnIfExists(ctx, tx, "teammates", "profile", "member_key"); err != nil {
		return err
	}
	if err := migrationRenameColumnIfExists(ctx, tx, "team_member_bindings", "profile_key", "member_key"); err != nil {
		return err
	}
	if err := migrationUpdateBindingMemberKeys(ctx, tx, profileToMember); err != nil {
		return err
	}
	if err := migrationUpdateTeammateMemberKeys(ctx, tx, runSnapshots); err != nil {
		return err
	}
	return migrationDropLegacyProfileSchema(ctx, tx)
}
