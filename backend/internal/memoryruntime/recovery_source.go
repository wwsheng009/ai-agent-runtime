package memoryruntime

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
)

const (
	captureQueue   = "capture_jobs"
	legacyQueue    = "legacy_jobs"
	digestQueue    = "digest_sessions"
	rollupQueue    = "rollup_sessions"
	thresholdQueue = "threshold_sessions"
)

// Missing here is not proof of deletion. Never put a hold on the shared
// job/digest. Adapters without a stable local identity stay in-memory only.
func (r *Runtime) recoverySourceKey() string {
	src, ok := r.Source.(*ChatSessionSource)
	if !ok || src == nil || src.Manager == nil || r.Store == nil || !r.captureStoreMatches() {
		return ""
	}
	// CLI startup uses lazy storage. Both it and the eager SQLite adapter
	// expose the durable path without opening or creating the session DB.
	db, ok := src.Manager.GetStorage().(interface {
		chat.SessionStorageTurnCaptureReceiptStore
		Path() string
	})
	if !ok {
		return ""
	}
	path, workspace := chat.CaptureWorkspaceKey(db.Path()), chat.CaptureWorkspaceKey(r.Config.Workspace)
	user := strings.TrimSpace(src.UserID)
	if path == "" || workspace == "" || user == "" {
		return ""
	}
	key := path + "\x00" + user + "\x00" + workspace
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

type recoveryBatch struct {
	store         *memorystore.Store
	source, queue string
	now           time.Time
	local         *recoveryMisses
	misses        map[string]string
}

func (r *Runtime) recoveryBatch(queue string, fallback *recoveryMisses) *recoveryBatch {
	return &recoveryBatch{store: r.Store, source: r.recoverySourceKey(), queue: queue, local: fallback, now: r.now()}
}

func (b *recoveryBatch) filter() *memorystore.RecoveryFilter {
	if b.source == "" {
		return &memorystore.RecoveryFilter{LocalIDs: b.local.excluded(b.now)}
	}
	return &memorystore.RecoveryFilter{Source: b.source, Queue: b.queue, Now: b.now}
}

func (b *recoveryBatch) miss(id, reason string) {
	if b.source == "" {
		b.local.deferLocal(id, b.now)
		return
	}
	if b.misses == nil {
		b.misses = make(map[string]string)
	}
	b.misses[id] = reason
}

func (b *recoveryBatch) finish(ctx context.Context, resultErr *error) {
	if len(b.misses) > 0 {
		if err := b.store.RecordRecoveryMisses(ctx, b.source, b.queue, b.misses, b.now); err != nil {
			*resultErr = errors.Join(*resultErr, err)
		}
	}
}

type recoveryMisses struct {
	mu    sync.Mutex
	until map[string]time.Time
}

func (m *recoveryMisses) excluded(now time.Time) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	ids := make([]string, 0, len(m.until))
	for id, until := range m.until {
		if now.Before(until) {
			ids = append(ids, id)
		} else {
			delete(m.until, id)
		}
	}
	return ids
}

func (m *recoveryMisses) deferLocal(id string, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.until == nil {
		m.until = make(map[string]time.Time)
	}
	if len(m.until) < 4096 {
		m.until[id] = now.Add(15 * time.Minute)
	}
}

func (result *RunResult) skipSource(reason string) {
	result.Skipped++
	result.Ignored = append(result.Ignored, reason)
}

// Only classify errors from the canonical lookup itself. In particular, a
// missing project digest, invalid range, cancellation or I/O failure is not
// evidence that the queue item belongs to a different session database.
func sourceLookupMiss(err error) bool {
	return errors.Is(err, sql.ErrNoRows) || errors.Is(err, chat.ErrSessionNotFound) ||
		errors.Is(err, errSessionUserMismatch)
}

// findSession enforces the configured user, including for legacy digests.
// Receipt ownership additionally requires a capture user; for mixed rollup
// queues defer that requirement until we have the actual digest prefix.
func (r *Runtime) digestRecoverySession(ctx context.Context, id string) (SessionRef, string, error) {
	session, err := r.findSession(ctx, id)
	if sourceLookupMiss(err) {
		return SessionRef{}, "session_not_in_local_scope", nil
	}
	if err != nil {
		return SessionRef{}, "", err
	}
	if !r.captureStoreMatches() ||
		(r.Config.Workspace != "" && !sameWorkspace(r.Config.Workspace, session.WorkspacePath)) {
		return SessionRef{}, "session_workspace_mismatch", nil
	}
	return session, "", nil
}

func (r *Runtime) recoverySession(ctx context.Context, id string) (SessionRef, string, error) {
	session, reason, err := r.digestRecoverySession(ctx, id)
	if err != nil || reason != "" {
		return session, reason, err
	}
	if owner, ok := r.Source.(interface{ ownsCapture(string, SessionRef) bool }); ok &&
		!owner.ownsCapture(r.Config.Workspace, session) {
		return SessionRef{}, "session_not_in_local_scope", nil
	}
	return session, "", nil
}

// Session IDs and generations alone can coincide in two stores. Check the
// immutable receipt identity for the entire prefix before moving a watermark.
func (r *Runtime) rollupSource(ctx context.Context, session SessionRef, digests []memorystore.TurnDigest) (string, error) {
	source, ok := r.Source.(TurnCaptureReceiptSource)
	for _, digest := range digests {
		if digest.CaptureReceiptID == "" {
			continue // pre-receipt history
		}
		if !ok {
			return "receipt_source_unavailable", nil
		}
		receipt, err := source.GetTurnCaptureReceipt(ctx, digest.CaptureReceiptID)
		if sourceLookupMiss(err) {
			return "receipt_not_in_local_scope", nil
		}
		if err != nil {
			return "", err
		}
		if receipt.State != "materialized" || !r.ownsCapture(session, receipt) || !sameTurnCaptureIdentity(digest,
			turnCaptureFromCanonicalReceipt(receipt, r.Store.ProjectKey())) {
			return "receipt_identity_mismatch", nil
		}
	}
	return "", nil
}
