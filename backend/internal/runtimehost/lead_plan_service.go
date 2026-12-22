package runtimehost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

var (
	ErrLeadPlanNotGoalDriven = errors.New("Team Run is not goal_driven")
	ErrLeadPlanUnavailable   = errors.New("Lead Plan service is unavailable")
)

type LeadPlanProposalServiceRequest struct {
	OwnerID         string
	WorkspaceID     string
	RunID           string
	ExpectedVersion int64
	Instruction     string
	Provider        string
	Model           string
	ReasoningEffort string
	RequestID       string
}

type LeadPlanProposalServiceResult struct {
	Proposal             team.LeadPlanProposal   `json:"proposal"`
	CanonicalProposal    json.RawMessage         `json:"canonical_proposal,omitempty"`
	Valid                bool                    `json:"valid"`
	Findings             []team.TeamPlanFinding  `json:"findings"`
	Provenance           team.LeadPlanProvenance `json:"provenance"`
	BaseRunVersion       int64                   `json:"base_run_version"`
	BaseSnapshotChecksum string                  `json:"base_snapshot_checksum"`
	RequestID            string                  `json:"request_id"`
	Adapter              string                  `json:"adapter"`
	ToolsEnabled         bool                    `json:"tools_enabled"`
	SkillsEnabled        bool                    `json:"skills_enabled"`
	Persisted            bool                    `json:"persisted"`
}

type LeadPlanRouteResolver func(
	ctx context.Context,
	provider, model, reasoningEffort string,
) (resolvedProvider, resolvedModel, resolvedReasoning string, err error)

// LeadPlanProposalService is the shared core behind the HTTP and chat-tool
// proposal surfaces. It only reads the Run draft and returns a proposal; it
// never applies a plan or starts execution.
type LeadPlanProposalService struct {
	Store           team.TeamTemplateRunStore
	LLMRuntime      *llm.LLMRuntime
	RouteResolver   LeadPlanRouteResolver
	MaxOutputTokens int
}

func (s *LeadPlanProposalService) Propose(
	ctx context.Context,
	request LeadPlanProposalServiceRequest,
) (*LeadPlanProposalServiceResult, error) {
	if s == nil || s.Store == nil || s.LLMRuntime == nil {
		return nil, fmt.Errorf("%w: Team store and LLM runtime are required", ErrLeadPlanUnavailable)
	}
	ownerID := strings.TrimSpace(request.OwnerID)
	workspaceID := strings.TrimSpace(request.WorkspaceID)
	runID := strings.TrimSpace(request.RunID)
	if ownerID == "" || workspaceID == "" || runID == "" || request.ExpectedVersion <= 0 {
		return nil, fmt.Errorf("owner, workspace, run_id, and positive expected_version are required")
	}
	run, err := s.Store.GetTeamRun(ctx, ownerID, runID)
	if err != nil {
		return nil, err
	}
	if run == nil || run.WorkspaceID != workspaceID {
		return nil, team.ErrTeamRunNotFound
	}
	if run.Status != team.TeamRunStatusDraft || run.Phase != team.TeamRunPhaseDraft || run.StartedAt != nil {
		return nil, team.ErrTeamRunNotEditable
	}
	if run.Version != request.ExpectedVersion {
		return nil, fmt.Errorf("%w: expected %d, current %d",
			team.ErrTeamRunVersionConflict, request.ExpectedVersion, run.Version)
	}
	planningContext, err := team.TeamRunPlanProposalContext(*run)
	if err != nil {
		return nil, err
	}
	if planningContext.Mode != team.TeamTemplatePlanningModeGoalDriven {
		return nil, ErrLeadPlanNotGoalDriven
	}
	if planningContext.Template == nil {
		return nil, fmt.Errorf("%w: Run has no frozen Template roster", ErrLeadPlanUnavailable)
	}

	provider := strings.TrimSpace(request.Provider)
	model := strings.TrimSpace(request.Model)
	reasoningEffort := strings.TrimSpace(request.ReasoningEffort)
	if s.RouteResolver != nil {
		provider, model, reasoningEffort, err = s.RouteResolver(ctx, provider, model, reasoningEffort)
		if err != nil {
			return nil, err
		}
	}
	if provider == "" {
		provider = strings.TrimSpace(s.LLMRuntime.DefaultProvider())
	}
	if model == "" {
		model = strings.TrimSpace(s.LLMRuntime.DefaultModel())
	}
	if reasoningEffort == "" {
		reasoningEffort = "medium"
	}
	if provider == "" || model == "" {
		return nil, fmt.Errorf("%w: provider/model route is unavailable", ErrLeadPlanUnavailable)
	}
	requestID := strings.TrimSpace(request.RequestID)
	if requestID == "" {
		requestID = "lead-plan-" + run.ID
	}
	prompt := BuildLeadPlanPrompt(planningContext, request.Instruction)
	provenance := team.LeadPlanProvenance{
		RequestID:            requestID,
		Adapter:              LeadPlanAdapterLLM,
		Provider:             provider,
		Model:                model,
		ReasoningEffort:      reasoningEffort,
		BaseRunVersion:       run.Version,
		BaseSnapshotChecksum: run.SnapshotChecksum,
		TemplateKey:          planningContext.Template.TemplateKey,
		TemplateRevisionID:   run.TemplateRevisionID,
		TemplateContentHash:  run.TemplateContentHash,
		LeadRoleName:         planningContext.Template.Lead.Name,
	}
	sessionRequest := team.LeadPlanSessionRequest{
		Adapter:         LeadPlanAdapterLLM,
		RequestID:       requestID,
		Prompt:          prompt,
		Provider:        provider,
		Model:           model,
		ReasoningEffort: reasoningEffort,
		Boundary: team.LeadPlanSessionBoundary{
			PermissionMode: team.LeadPlanSessionPermissionModeNone,
		},
		Provenance: provenance,
	}
	if err := team.ValidateLeadPlanSessionRequest(sessionRequest); err != nil {
		return nil, err
	}
	adapter := NewLLMLeadPlanSession(s.LLMRuntime)
	if s.MaxOutputTokens > 0 {
		adapter.MaxOutputTokens = s.MaxOutputTokens
	}
	sessionResponse, err := adapter.Generate(ctx, sessionRequest)
	if err != nil {
		return nil, err
	}
	if err := team.ValidateLeadPlanSessionResponse(sessionRequest, sessionResponse); err != nil {
		return nil, err
	}
	canonical, proposal, findings := team.ParseLeadPlanProposalText(
		sessionResponse.Text, sessionResponse.Provenance, planningContext.Template, planningContext.Goal,
	)
	if findings == nil {
		findings = []team.TeamPlanFinding{}
	}
	valid := canonical != nil
	for _, finding := range findings {
		if strings.EqualFold(finding.Severity, "error") {
			valid = false
		}
	}
	return &LeadPlanProposalServiceResult{
		Proposal:             proposal,
		CanonicalProposal:    canonical,
		Valid:                valid,
		Findings:             findings,
		Provenance:           sessionResponse.Provenance,
		BaseRunVersion:       run.Version,
		BaseSnapshotChecksum: run.SnapshotChecksum,
		RequestID:            requestID,
		Adapter:              LeadPlanAdapterLLM,
		ToolsEnabled:         false,
		SkillsEnabled:        false,
		Persisted:            false,
	}, nil
}

type leadPlanPromptMember struct {
	MemberKey   string `json:"member_key"`
	DisplayName string `json:"display_name,omitempty"`
	RoleName    string `json:"role_name,omitempty"`
	Description string `json:"description,omitempty"`
	RolePrompt  string `json:"role_prompt,omitempty"`
	Capacity    int    `json:"capacity,omitempty"`
	Enabled     bool   `json:"enabled"`
	Lead        bool   `json:"lead,omitempty"`
}

// BuildLeadPlanPrompt creates the bounded, untrusted-data-wrapped context for
// a Lead planning call. It never includes sessions, credentials, or live
// mutable registry state.
func BuildLeadPlanPrompt(planningContext *team.TeamRunPlanningContext, instruction string) string {
	if planningContext == nil || planningContext.Template == nil {
		return ""
	}
	members := make([]leadPlanPromptMember, 0, len(planningContext.Template.Members)+1)
	leadRole := planningContext.Template.Lead
	lead := leadPlanPromptMember{
		MemberKey:   "lead",
		DisplayName: "Lead",
		RoleName:    leadPlanPromptText(leadRole.Name, 160),
		Description: leadPlanPromptText(leadRole.Description, 320),
		RolePrompt:  leadPlanPromptText(leadRole.RolePrompt, 800),
		Capacity:    1,
		Enabled:     true,
		Lead:        true,
	}
	members = append(members, lead)
	for _, member := range planningContext.Template.Members {
		if !member.Enabled {
			continue
		}
		entry := leadPlanPromptMember{
			MemberKey:   member.MemberKey,
			DisplayName: leadPlanPromptText(member.DisplayName, 160),
			RoleName:    leadPlanPromptText(member.Role.Name, 160),
			Description: leadPlanPromptText(member.Role.Description, 320),
			RolePrompt:  leadPlanPromptText(member.Role.RolePrompt, 800),
			Capacity:    member.Capacity,
			Enabled:     true,
		}
		members = append(members, entry)
	}
	roster, _ := json.Marshal(struct {
		TemplateKey  string                  `json:"template_key"`
		Name         string                  `json:"name"`
		Description  string                  `json:"description,omitempty"`
		PlanningMode string                  `json:"planning_mode"`
		Limits       team.TeamTemplateLimits `json:"limits"`
		Members      []leadPlanPromptMember  `json:"members"`
	}{
		TemplateKey:  planningContext.Template.TemplateKey,
		Name:         leadPlanPromptText(planningContext.Template.Name, 160),
		Description:  leadPlanPromptText(planningContext.Template.Description, 500),
		PlanningMode: planningContext.Mode,
		Limits:       planningContext.Template.Limits,
		Members:      members,
	})
	lines := []string{
		"<run_goal>",
		leadPlanPromptText(planningContext.Goal, 4096),
		"</run_goal>",
		"",
	}
	if strings.TrimSpace(instruction) != "" {
		lines = append(lines, "<user_instruction>", instruction, "</user_instruction>", "")
	}
	lines = append(lines,
		"<team_roster>",
		string(roster),
		"</team_roster>",
		"",
		"Return exactly one Lead plan proposal JSON object using only the schema and rules in the system instruction.",
	)
	return strings.Join(lines, "\n")
}

func leadPlanPromptText(value string, limit int) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	value = strings.Map(func(r rune) rune {
		switch r {
		case '\n', '\r', '\t':
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, value)
	value = strings.Join(strings.Fields(value), " ")
	if limit <= 0 {
		return value
	}
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit]) + "..."
}

func firstNonEmptyLeadPlan(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}
