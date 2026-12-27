package memoryruntime

import (
	"context"
	"sort"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
)

// The scheduler clock can precede the store's valid_from timestamp (notably
// immediately after a promotion). Never evaluate validity before that write.
func (c *Consolidator) selectionTime() time.Time {
	now := time.Now().UTC()
	if scheduled := c.now(); scheduled.After(now) {
		return scheduled
	}
	return now
}

func (c *Consolidator) promoteBatch(ctx context.Context, progress *memorystore.ConsolidationProgress) error {
	now := c.selectionTime()
	maxPromotions := min(c.Config.MaxConsolidationRecords, 2048)
	budget := min(2048, max(400, 2*maxPromotions))
	for progress.Scanned < budget {
		n := min(200, budget-progress.Scanned)
		page, err := c.Store.ConsolidationCandidates(ctx, now, *progress, n+1)
		if err != nil {
			return err
		}
		for i, record := range page {
			if i == n || progress.Promoted >= maxPromotions {
				break
			}
			progress.Scanned++
			progress.After, progress.ID = record.UpdatedAt.UTC().Format(time.RFC3339Nano), record.ID
			if record.Confidence < c.Config.MinCandidateConfidence || !c.Store.ConsolidationEligible(record, now) ||
				secretBlocksMemory(c.Config, record.Text) {
				continue
			}
			if _, err := c.Store.PromoteCandidateRevision(ctx, record.ID, record.Revision); err != nil {
				return err
			}
			progress.Promoted++
			if progress.Promoted == maxPromotions && i+1 < len(page) {
				return nil
			}
		}
		if len(page) <= n {
			progress.After, progress.ID = "", ""
			break
		}
	}
	return nil
}

func summaryPreferred(left, right memorystore.Record) bool {
	confirmed := func(r memorystore.Record) bool {
		return r.TrustLevel == memorystore.TrustUserConfirmed || r.TrustLevel == memorystore.TrustUserExplicit
	}
	if confirmed(left) != confirmed(right) {
		return confirmed(left)
	}
	if left.UseCount != right.UseCount {
		return left.UseCount > right.UseCount
	}
	if left.Confidence != right.Confidence {
		return left.Confidence > right.Confidence
	}
	if !left.LastUsedAt.Equal(right.LastUsedAt) {
		return left.LastUsedAt.After(right.LastUsedAt)
	}
	if !left.UpdatedAt.Equal(right.UpdatedAt) {
		return left.UpdatedAt.After(right.UpdatedAt)
	}
	return left.ID < right.ID
}

// Reserve headroom after conflict resolution, not before it. Pinned/manual
// anchors have a separate injection budget and cannot consume these slots.
func (c *Consolidator) summaryInputs(active []memorystore.Record) []memorystore.Record {
	items := summaryEligible(active)
	sort.Slice(items, func(i, j int) bool { return summaryPreferred(items[i], items[j]) })
	limit := c.Config.MaxConsolidationRecords
	if len(items) <= limit {
		return items
	}
	selected := make([]memorystore.Record, 0, limit)
	seen := make(map[string]bool, limit)
	add := func(item memorystore.Record) bool {
		if len(selected) == limit || seen[item.ID] {
			return false
		}
		seen[item.ID] = true
		selected = append(selected, item)
		return true
	}
	for _, kind := range []string{"preference", "correction", "decision"} {
		for _, item := range items {
			if item.Kind == kind && add(item) {
				break
			}
		}
	}
	for _, item := range items {
		add(item)
		if len(selected) == limit {
			break
		}
	}
	return selected
}
