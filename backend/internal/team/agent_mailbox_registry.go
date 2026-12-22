package team

import (
	"context"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
)

// AgentControlMailboxRegistry adapts Team Run mailbox storage to the shared
// AgentControl mailbox registry backed by agent_control_mailbox_records.
type AgentControlMailboxRegistry struct {
	Store Store
}

var _ agentcontrol.MailboxRegistryReader = AgentControlMailboxRegistry{}
var _ agentcontrol.MailboxRegistrySequencer = AgentControlMailboxRegistry{}

type agentControlMailboxRecordReaderStore interface {
	ListAgentControlMailboxRecords(ctx context.Context, filter agentcontrol.MailboxRecordFilter) ([]agentcontrol.MailboxRecord, error)
}

type agentControlMailboxRecordSequencerStore interface {
	LastAgentControlMailboxRecordSeq(ctx context.Context, filter agentcontrol.MailboxRecordFilter) (int64, error)
}

// NewAgentControlMailboxRegistry creates a mailbox registry projection over a
// team store.
func NewAgentControlMailboxRegistry(store Store) AgentControlMailboxRegistry {
	return AgentControlMailboxRegistry{Store: store}
}

// ListAgentControlMailboxRecords returns team-scoped AgentControl mailbox
// records.
func (r AgentControlMailboxRegistry) ListAgentControlMailboxRecords(ctx context.Context, filter agentcontrol.MailboxRecordFilter) ([]agentcontrol.MailboxRecord, error) {
	if r.Store == nil {
		return nil, nil
	}
	filter = normalizeTeamMailboxRecordFilter(filter)
	if filter.Scope != "" && filter.Scope != agentcontrol.MailboxScopeTeam {
		return nil, nil
	}
	if filter.Workflow != agentcontrol.WorkflowSpawnTeam {
		return nil, nil
	}
	reader, ok := r.Store.(agentControlMailboxRecordReaderStore)
	if !ok {
		return nil, nil
	}
	return reader.ListAgentControlMailboxRecords(ctx, filter)
}

// LastAgentControlMailboxRecordSeq returns the team-scoped mailbox registry
// high-water mark.
func (r AgentControlMailboxRegistry) LastAgentControlMailboxRecordSeq(ctx context.Context, filter agentcontrol.MailboxRecordFilter) (int64, error) {
	if r.Store == nil {
		return 0, nil
	}
	filter = normalizeTeamMailboxRecordFilter(filter)
	if filter.Scope != "" && filter.Scope != agentcontrol.MailboxScopeTeam {
		return 0, nil
	}
	if filter.Workflow != agentcontrol.WorkflowSpawnTeam {
		return 0, nil
	}
	sequencer, ok := r.Store.(agentControlMailboxRecordSequencerStore)
	if !ok {
		return 0, nil
	}
	return sequencer.LastAgentControlMailboxRecordSeq(ctx, filter)
}

func normalizeTeamMailboxRecordFilter(filter agentcontrol.MailboxRecordFilter) agentcontrol.MailboxRecordFilter {
	filter = filter.Normalize()
	if filter.Scope == "" {
		filter.Scope = agentcontrol.MailboxScopeTeam
	}
	if filter.Workflow == "" {
		filter.Workflow = agentcontrol.WorkflowSpawnTeam
	}
	return filter
}

// AgentControlMailboxRecord projects one native team mailbox message into the
// shared AgentControl mailbox read model.
func AgentControlMailboxRecord(message MailMessage) agentcontrol.MailboxRecord {
	taskID := ""
	if message.TaskID != nil {
		taskID = strings.TrimSpace(*message.TaskID)
	}
	metadata := map[string]interface{}{}
	for key, value := range message.Metadata {
		metadata[key] = value
	}
	seq := message.ControlSeq
	if seq <= 0 {
		seq = message.Seq
	}
	return agentcontrol.MailboxRecord{
		Seq:       seq,
		GlobalSeq: message.GlobalSeq,
		Workflow:  agentcontrol.WorkflowSpawnTeam,
		Scope:     agentcontrol.MailboxScopeTeam,
		TeamID:    strings.TrimSpace(message.TeamID),
		TeamSeq:   message.Seq,
		MessageID: strings.TrimSpace(message.ID),
		FromAgent: strings.TrimSpace(message.FromAgent),
		ToAgent:   strings.TrimSpace(message.ToAgent),
		TaskID:    taskID,
		Kind:      strings.TrimSpace(message.Kind),
		Body:      strings.TrimSpace(message.Body),
		Metadata:  metadata,
		CreatedAt: message.CreatedAt,
		AckedAt:   cloneMailboxAckedAt(message.AckedAt),
	}.Normalize()
}

func cloneMailboxAckedAt(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}
