package team

import (
	"context"
	"strings"
)

// TeamSummarySnapshot is independent of the page of events a caller consumed.
// Text may contain a usable fallback even when primary generation failed.
type TeamSummarySnapshot struct {
	State string
	Text  string
	Event *TeamEventRecord
}

// ExplicitCancellation requires a validated Run control event, not just a
// canceled Team or an observation made before a summary was applicable.
func (s TeamSummarySnapshot) ExplicitCancellation() bool {
	return s.Event != nil && s.Event.Type == "team.run.canceled"
}

// ReadTeamSummary resolves a Team when the observer only has its legacy ID.
func ReadTeamSummary(ctx context.Context, store Store, teamID string, status TeamStatus) (TeamSummarySnapshot, error) {
	ref := TeamRunTerminalRef{TeamID: teamID}
	if status == TeamStatusCanceled {
		if reader, ok := store.(TeamRunTerminalRefReader); ok {
			run, err := reader.GetTeamRunTerminalRef(ctx, teamID)
			if err != nil {
				return TeamSummarySnapshot{}, err
			}
			if run != nil {
				ref = *run
			}
		}
	}
	return ref.ReadSummary(ctx, store, status)
}

// ReadSummary uses the known Run binding rather than looking it up a second
// time. The caller's Team status can be newer than the Run projection.
func (ref TeamRunTerminalRef) ReadSummary(ctx context.Context, store Store, status TeamStatus) (TeamSummarySnapshot, error) {
	if status == TeamStatusCanceled {
		event, err := ref.CancellationEvent(ctx, store)
		if err != nil {
			return TeamSummarySnapshot{}, err
		}
		if event != nil {
			return TeamSummarySnapshot{State: TeamRunSummaryNotApplicable, Event: event}, nil
		}
	}
	event, err := readLatestSummaryEvent(ctx, store, ref.TeamID)
	if err != nil {
		return TeamSummarySnapshot{}, err
	}
	return summarySnapshot(status, event), nil
}

func summarySnapshot(status TeamStatus, event *TeamEventRecord) TeamSummarySnapshot {
	snapshot := TeamSummarySnapshot{State: TeamRunSummaryNotApplicable}
	if IsTerminalTeamStatus(status) {
		snapshot.State = TeamRunSummaryPending
	}
	if event == nil {
		return snapshot
	}
	switch event.Type {
	case "team.summary.failed":
		snapshot.Event = event
		snapshot.State = TeamRunSummaryFailed
	case "team.summary":
		snapshot.Event = event
		text, _ := event.Payload["summary"].(string)
		snapshot.Text = strings.TrimSpace(text)
		if snapshot.Text != "" {
			snapshot.State = TeamRunSummaryReady
			if kind, _ := event.Payload["error_type"].(string); strings.TrimSpace(kind) != "" {
				snapshot.State = TeamRunSummaryFailed
			}
		}
	}
	return snapshot
}

func readLatestSummaryEvent(ctx context.Context, store Store, teamID string) (*TeamEventRecord, error) {
	if reader, ok := store.(LatestTeamSummaryReader); ok {
		return reader.GetLatestTeamSummary(ctx, teamID)
	}
	var latest *TeamEventRecord
	for _, kind := range []string{"team.summary", "team.summary.failed"} {
		events, err := store.ListTeamEvents(ctx, TeamEventFilter{TeamID: teamID, EventType: kind})
		if err != nil {
			return nil, err
		}
		for i := range events {
			if events[i].Type == kind && (latest == nil || events[i].Seq > latest.Seq) {
				latest = &events[i]
			}
		}
	}
	return latest, nil
}
