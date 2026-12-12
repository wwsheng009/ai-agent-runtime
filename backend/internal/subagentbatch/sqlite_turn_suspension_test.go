package subagentbatch

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func markResultsConsumedForTest(
	t *testing.T,
	store BatchStore,
	sessionID, turnID string,
) {
	t.Helper()
	ctx := context.Background()
	record, ok, err := store.GetTurnSuspension(ctx, sessionID, turnID)
	require.NoError(t, err)
	require.True(t, ok)
	require.NotNil(t, record)
	matched, err := MarkTurnResultsConsumedForIdentity(
		ctx,
		store,
		sessionID,
		turnID,
		record.EpisodeID,
		record.ParkedAt,
		record.Epoch,
	)
	require.NoError(t, err)
	require.True(t, matched)
}

// TestSQLiteBatchStoreIsDurable pins the I9 capability probe (§6.13): only an
// on-disk store may answer true, because the runtime parks turns there.
func TestSQLiteBatchStoreIsDurable(t *testing.T) {
	cases := []struct {
		name string
		cfg  *StoreConfig
		want bool
	}{
		{name: "nil config is in-memory", cfg: nil, want: false},
		{name: "empty config is in-memory", cfg: &StoreConfig{}, want: false},
		{name: "explicit memory dsn", cfg: &StoreConfig{DSN: "file:batches?mode=memory&cache=shared"}, want: false},
		{name: "memory path", cfg: &StoreConfig{Path: ":memory:"}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, err := NewSQLiteBatchStore(tc.cfg)
			if err != nil {
				t.Fatalf("NewSQLiteBatchStore: %v", err)
			}
			defer store.Close()
			if got := store.IsDurable(); got != tc.want {
				t.Fatalf("IsDurable() = %v, want %v", got, tc.want)
			}
		})
	}

	fileStore, err := NewSQLiteBatchStore(&StoreConfig{Path: filepath.Join(t.TempDir(), "batches.db")})
	if err != nil {
		t.Fatalf("NewSQLiteBatchStore(file): %v", err)
	}
	defer fileStore.Close()
	if !fileStore.IsDurable() {
		t.Fatal("a file-backed store must report durable")
	}
}

// TestClearTurnSuspensionIfMatchFencesEpoch pins the race fixed by
// the epoch fence: appending a new obligation keeps (episode, parked_at)
// stable while advancing settlement_epoch. A settle observer that captured the
// previous segment must not delete the newly appended obligation.
func TestClearTurnSuspensionIfMatchFencesEpoch(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteBatchStore(&StoreConfig{Path: filepath.Join(t.TempDir(), "clear-epoch.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	now := time.Now().UTC().Truncate(time.Millisecond)
	require.NoError(t, store.ParkTurnSuspension(ctx, &TurnSuspension{
		TurnID:        "turn-epoch-fence",
		EpisodeID:     "ep-epoch-fence",
		SessionID:     "sess-epoch-fence",
		RootScopeID:   "sess-epoch-fence",
		ObligationIDs: []string{"batch-1"},
		ParkedAt:      now,
	}))
	stale, ok, err := store.GetTurnSuspension(ctx, "sess-epoch-fence", "turn-epoch-fence")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, 0, stale.Epoch)

	// Same park episode: parked_at stays stable, but the result segment advances.
	appended, _, changed, err := AppendTurnSuspensionObligation(
		ctx,
		store,
		"sess-epoch-fence",
		"turn-epoch-fence",
		"ep-epoch-fence",
		"sess-epoch-fence",
		"batch-2",
		false,
	)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, 1, appended.Epoch)
	require.True(t, appended.ParkedAt.Equal(now))

	matched, err := ClearTurnSuspensionIfMatch(ctx, store, stale)
	require.NoError(t, err)
	require.False(t, matched, "a stale settlement segment must not clear the new obligation")
	current, ok, err := store.GetTurnSuspension(ctx, "sess-epoch-fence", "turn-epoch-fence")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, []string{"batch-1", "batch-2"}, current.ObligationIDs)
	require.Equal(t, 1, current.Epoch)

	fresh, ok, err := store.GetTurnSuspension(ctx, "sess-epoch-fence", "turn-epoch-fence")
	require.NoError(t, err)
	require.True(t, ok)
	matched, err = ClearTurnSuspensionIfMatch(ctx, store, fresh)
	require.NoError(t, err)
	require.True(t, matched)
	_, ok, err = store.GetTurnSuspension(ctx, "sess-epoch-fence", "turn-epoch-fence")
	require.NoError(t, err)
	require.False(t, ok)
}

// TestClearTurnSuspensionIfMatchDoesNotDeleteReparkedSegment simulates the
// interleaving from the audit without a production hook: the identity-guarded
// DELETE fires a trigger that immediately parks a newer epoch. The clear must
// stop after that single guarded DELETE; a second unguarded DELETE would also
// remove the freshly parked row.
func TestClearTurnSuspensionIfMatchDoesNotDeleteReparkedSegment(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteBatchStore(&StoreConfig{Path: filepath.Join(t.TempDir(), "clear-interleave.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	const sessionID = "sess-clear-interleave"
	const turnID = "turn-clear-interleave"
	const episodeID = "ep-clear-interleave"
	require.NoError(t, store.ParkTurnSuspension(ctx, &TurnSuspension{
		SessionID:     sessionID,
		TurnID:        turnID,
		EpisodeID:     episodeID,
		RootScopeID:   sessionID,
		ObligationIDs: []string{"batch-old"},
		ParkedAt:      time.Now().UTC().Truncate(time.Millisecond),
	}))
	record, found, err := store.GetTurnSuspension(ctx, sessionID, turnID)
	require.NoError(t, err)
	require.True(t, found)

	dbGetter, ok := store.(interface {
		dbc(context.Context) (*sql.DB, error)
	})
	require.True(t, ok)
	db, err := dbGetter.dbc(ctx)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `CREATE TABLE clear_interleave_once (marker INTEGER PRIMARY KEY)`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `
CREATE TRIGGER clear_interleave_repark
AFTER DELETE ON turn_suspensions
WHEN OLD.session_id = '`+sessionID+`'
 AND NOT EXISTS (SELECT 1 FROM clear_interleave_once)
BEGIN
	INSERT INTO clear_interleave_once(marker) VALUES (1);
	INSERT INTO turn_suspensions (
		session_id, turn_id, root_scope_id, obligation_ids_json, parked_at,
		decision_window_until, updated_at, episode_id, obligation_policies_json,
		results_consumed, report_seq, last_report_at, reported_obligation_ids_json,
		status, epoch, lease_owner, lease_until, attempt, next_attempt_at,
		resumed_at, completed_at, version
	) VALUES (
		OLD.session_id, OLD.turn_id, OLD.root_scope_id, OLD.obligation_ids_json, OLD.parked_at,
		OLD.decision_window_until, OLD.updated_at, OLD.episode_id, OLD.obligation_policies_json,
		OLD.results_consumed, OLD.report_seq, OLD.last_report_at, OLD.reported_obligation_ids_json,
		'parked', OLD.epoch + 1, '', NULL, OLD.attempt, OLD.next_attempt_at,
		OLD.resumed_at, OLD.completed_at, OLD.version + 1
	);
END`)
	require.NoError(t, err)

	matched, err := ClearTurnSuspensionIfMatch(ctx, store, record)
	require.NoError(t, err)
	require.True(t, matched)

	fresh, found, err := store.GetTurnSuspension(ctx, sessionID, turnID)
	require.NoError(t, err)
	require.True(t, found, "a segment parked during the clear must survive")
	require.Equal(t, record.Epoch+1, fresh.Epoch)
	require.Equal(t, TurnStatusParked, fresh.Status)
}

// TestTurnSuspensionRetryEpochCAS pins the bounded retry mutation used when a
// parked turn settled but the parent never consumed the child results: the bump
// is identity-fenced, bounded, and stops after results are consumed.
func TestTurnSuspensionRetryAttemptCAS(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteBatchStore(&StoreConfig{Path: filepath.Join(t.TempDir(), "batches.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	parkedAt := time.Now().UTC().Truncate(time.Millisecond)
	require.NoError(t, store.ParkTurnSuspension(ctx, &TurnSuspension{
		TurnID:        "turn-retry",
		EpisodeID:     "ep-retry",
		SessionID:     "sess-retry",
		RootScopeID:   "sess-retry",
		ObligationIDs: []string{AgentSessionObligationID("child-retry")},
		ParkedAt:      parkedAt,
	}))
	retryStore, ok := store.(TurnSuspensionRetryStore)
	require.True(t, ok, "durable store must implement TurnSuspensionRetryStore")
	record, ok, err := store.GetTurnSuspension(ctx, "sess-retry", "turn-retry")
	require.NoError(t, err)
	require.True(t, ok)
	initialVersion := record.Version

	applied, err := retryStore.BumpUnconsumedSettlementRetry(ctx, "sess-retry", "turn-retry", "ep-retry", parkedAt, initialVersion, 2)
	require.NoError(t, err)
	require.True(t, applied)
	record, ok, err = store.GetTurnSuspension(ctx, "sess-retry", "turn-retry")
	require.NoError(t, err)
	require.True(t, ok)
	require.Zero(t, record.Epoch, "an unconsumed retry spends attempt, not epoch")
	require.Equal(t, 1, record.Attempt)
	versionAfterFirst := record.Version

	// The same run-end snapshot must not spend a second retry.
	applied, err = retryStore.BumpUnconsumedSettlementRetry(ctx, "sess-retry", "turn-retry", "ep-retry", parkedAt, initialVersion, 2)
	require.NoError(t, err)
	require.False(t, applied, "a stale version must be a benign CAS miss")

	applied, err = retryStore.BumpUnconsumedSettlementRetry(ctx, "sess-retry", "turn-retry", "ep-retry", parkedAt, versionAfterFirst, 2)
	require.NoError(t, err)
	require.True(t, applied)
	record, ok, err = store.GetTurnSuspension(ctx, "sess-retry", "turn-retry")
	require.NoError(t, err)
	require.True(t, ok)
	versionAtCeiling := record.Version
	applied, err = retryStore.BumpUnconsumedSettlementRetry(ctx, "sess-retry", "turn-retry", "ep-retry", parkedAt, versionAtCeiling, 2)
	require.NoError(t, err)
	require.False(t, applied, "the retry budget must be bounded")

	// A stale episode/parkedAt snapshot must not mutate the current row.
	applied, err = retryStore.BumpUnconsumedSettlementRetry(ctx, "sess-retry", "turn-retry", "ep-stale", parkedAt, versionAtCeiling, 2)
	require.NoError(t, err)
	require.False(t, applied)

	markResultsConsumedForTest(t, store, "sess-retry", "turn-retry")
	record, ok, err = store.GetTurnSuspension(ctx, "sess-retry", "turn-retry")
	require.NoError(t, err)
	require.True(t, ok)
	applied, err = retryStore.BumpUnconsumedSettlementRetry(ctx, "sess-retry", "turn-retry", "ep-retry", parkedAt, record.Version, 2)
	require.NoError(t, err)
	require.False(t, applied, "consumed results must not be retried")
}

func TestTurnResultsConsumedIdentityFence(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteBatchStore(&StoreConfig{Path: filepath.Join(t.TempDir(), "results-consumption.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	oldParkedAt := time.Now().UTC().Truncate(time.Millisecond)
	require.NoError(t, store.ParkTurnSuspension(ctx, &TurnSuspension{
		TurnID:        "turn-results-fence",
		EpisodeID:     "episode-old",
		SessionID:     "session-results-fence",
		RootScopeID:   "session-results-fence",
		ObligationIDs: []string{"batch-old"},
		ParkedAt:      oldParkedAt,
	}))
	oldRecord, ok, err := store.GetTurnSuspension(ctx, "session-results-fence", "turn-results-fence")
	require.NoError(t, err)
	require.True(t, ok)
	require.NotEmpty(t, oldRecord.SettlementIdentity())

	// Reusing the same turn id for a newer parked episode must not let a delayed
	// receipt from the old episode close the new synthesis gate.
	newParkedAt := oldParkedAt.Add(time.Second)
	require.NoError(t, store.ParkTurnSuspension(ctx, &TurnSuspension{
		TurnID:        "turn-results-fence",
		EpisodeID:     "episode-new",
		SessionID:     "session-results-fence",
		RootScopeID:   "session-results-fence",
		ObligationIDs: []string{"batch-new"},
		ParkedAt:      newParkedAt,
	}))
	newRecord, ok, err := store.GetTurnSuspension(ctx, "session-results-fence", "turn-results-fence")
	require.NoError(t, err)
	require.True(t, ok)
	require.False(t, newRecord.ResultsConsumed)

	matched, err := MarkTurnResultsConsumedForSettlementIdentity(
		ctx,
		store,
		"session-results-fence",
		"turn-results-fence",
		"episode-old",
		oldRecord.SettlementIdentity(),
	)
	require.NoError(t, err)
	require.False(t, matched, "a stale episode receipt must be a benign CAS miss")
	matched, err = MarkTurnResultsConsumedForIdentity(
		ctx,
		store,
		"session-results-fence",
		"turn-results-fence",
		"episode-old",
		oldParkedAt,
		0,
	)
	require.NoError(t, err)
	require.False(t, matched, "the old parked timestamp must not match the replacement row")

	newIdentity := newRecord.SettlementIdentity()
	require.NotEmpty(t, newIdentity)
	matched, err = MarkTurnResultsConsumedForSettlementIdentity(
		ctx,
		store,
		"session-results-fence",
		"turn-results-fence",
		"episode-new",
		oldRecord.SettlementIdentity(),
	)
	require.NoError(t, err)
	require.False(t, matched, "the wrong settlement identity must not close the new gate")
	matched, err = MarkTurnResultsConsumedForSettlementIdentity(
		ctx,
		store,
		"session-results-fence",
		"turn-results-fence",
		"episode-new",
		newIdentity,
	)
	require.NoError(t, err)
	require.True(t, matched)
	matched, err = MarkTurnResultsConsumedForSettlementIdentity(
		ctx,
		store,
		"session-results-fence",
		"turn-results-fence",
		"episode-new",
		newIdentity,
	)
	require.NoError(t, err)
	require.True(t, matched, "the same exact receipt must be idempotent")
	current, ok, err := store.GetTurnSuspension(ctx, "session-results-fence", "turn-results-fence")
	require.NoError(t, err)
	require.True(t, ok)
	require.True(t, current.ResultsConsumed)

	// Advancing settlement_epoch creates another result segment inside the same
	// episode. The prior segment's identity must be rejected as well.
	require.NoError(t, store.ParkTurnSuspension(ctx, &TurnSuspension{
		TurnID:        "turn-results-fence",
		EpisodeID:     "episode-new",
		SessionID:     "session-results-fence",
		RootScopeID:   "session-results-fence",
		ObligationIDs: []string{"batch-new"},
		ParkedAt:      newParkedAt,
		Epoch:         1,
	}))
	epochOne, ok, err := store.GetTurnSuspension(ctx, "session-results-fence", "turn-results-fence")
	require.NoError(t, err)
	require.True(t, ok)
	require.False(t, epochOne.ResultsConsumed)
	epochOneIdentity := epochOne.SettlementIdentity()
	require.NotEmpty(t, epochOneIdentity)
	matched, err = MarkTurnResultsConsumedForSettlementIdentity(
		ctx,
		store,
		"session-results-fence",
		"turn-results-fence",
		"episode-new",
		newIdentity,
	)
	require.NoError(t, err)
	require.False(t, matched, "the previous settlement epoch must not close the next segment")
	matched, err = MarkTurnResultsConsumedForSettlementIdentity(
		ctx,
		store,
		"session-results-fence",
		"turn-results-fence",
		"episode-new",
		epochOneIdentity,
	)
	require.NoError(t, err)
	require.True(t, matched)

	_, err = MarkTurnResultsConsumedForSettlementIdentity(
		ctx,
		store,
		"session-results-fence",
		"turn-results-fence",
		"episode-new",
		"",
	)
	require.Error(t, err, "durable result receipts require a settlement identity")
}

// A re-park keeps the episode but changes the result segment. An old receipt
// must never be downgraded to an episode-only acknowledgement.
func TestMarkTurnResultsConsumedRejectsSameEpisodeNewSegment(t *testing.T) {
	ctx := context.Background()
	store := openTurnStateStore(t, "episode-fallback.db")
	now := time.Now().UTC().Truncate(time.Millisecond)
	require.NoError(t, store.ParkTurnSuspension(ctx, &TurnSuspension{
		SessionID:     "sess-episode-fallback",
		TurnID:        "turn-episode-fallback",
		EpisodeID:     "ep-fallback",
		RootScopeID:   "sess-episode-fallback",
		ObligationIDs: []string{"batch-episode-fallback"},
		ParkedAt:      now,
	}))
	record, found, err := store.GetTurn(ctx, "sess-episode-fallback", "turn-episode-fallback")
	require.NoError(t, err)
	require.True(t, found)
	deliveredIdentity := record.SettlementIdentity()
	require.NotEmpty(t, deliveredIdentity)

	// The parent run ends before the receipt lands: the row re-parks at epoch+1.
	_, err = store.CompleteTurn(ctx, "sess-episode-fallback", "turn-episode-fallback", 0, false, now.Add(time.Second))
	require.NoError(t, err)

	matched, err := MarkTurnResultsConsumedForSettlementIdentity(
		ctx, store,
		"sess-episode-fallback", "turn-episode-fallback", "ep-fallback",
		deliveredIdentity,
	)
	require.NoError(t, err)
	require.False(t, matched, "the delivered identity belongs to the previous segment")

	repaired, found, err := store.GetTurn(ctx, "sess-episode-fallback", "turn-episode-fallback")
	require.NoError(t, err)
	require.True(t, found)
	require.False(t, repaired.ResultsConsumed)
	require.Equal(t, 1, repaired.Epoch)
	require.True(t, repaired.ParkedAt.Equal(record.ParkedAt))

	// A different episode is still refused: the fallback cannot consume a
	// newer logical wait that happens to reuse the turn id.
	require.NoError(t, store.ParkTurnSuspension(ctx, &TurnSuspension{
		SessionID:     "sess-episode-fallback",
		TurnID:        "turn-episode-fallback",
		EpisodeID:     "ep-newer",
		RootScopeID:   "sess-episode-fallback",
		ObligationIDs: []string{"batch-newer"},
		ParkedAt:      now.Add(time.Minute),
	}))
	matched, err = MarkTurnResultsConsumedForSettlementIdentity(
		ctx, store, "sess-episode-fallback", "turn-episode-fallback", "ep-fallback", deliveredIdentity,
	)
	require.NoError(t, err)
	require.False(t, matched)
	newer, found, err := store.GetTurn(ctx, "sess-episode-fallback", "turn-episode-fallback")
	require.NoError(t, err)
	require.True(t, found)
	require.False(t, newer.ResultsConsumed)
}

func TestTurnSuspensionObligationEpochHelpers(t *testing.T) {
	record := &TurnSuspension{}
	require.True(t, record.AppendObligation("child-a"))
	require.Equal(t, 0, record.Epoch, "the first obligation starts at epoch zero")
	require.False(t, record.AppendObligation("child-a"), "duplicate append is idempotent")
	require.Equal(t, 0, record.Epoch)

	record.ResultsConsumed = true
	require.True(t, record.MarkObligationReengaged("child-a"))
	require.Equal(t, 1, record.Epoch)
	require.False(t, record.ResultsConsumed)
	require.Equal(t, 0, record.Attempt)

	require.True(t, record.AppendObligation("child-b"))
	require.Equal(t, 2, record.Epoch)
}

func TestTurnSuspensionVersionCAS(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteBatchStore(&StoreConfig{Path: filepath.Join(t.TempDir(), "batches.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	create := &TurnSuspension{
		TurnID:        "turn-version",
		EpisodeID:     "ep-version",
		SessionID:     "sess-version",
		RootScopeID:   "sess-version",
		ObligationIDs: []string{"batch-version"},
		ParkedAt:      time.Now().UTC().Truncate(time.Millisecond),
	}
	applied, err := ParkTurnSuspensionVersioned(ctx, store, create)
	require.NoError(t, err)
	require.True(t, applied)
	require.EqualValues(t, 1, create.Version)

	stale, ok, err := store.GetTurnSuspension(ctx, "sess-version", "turn-version")
	require.NoError(t, err)
	require.True(t, ok)
	require.EqualValues(t, 1, stale.Version)

	// Another unconditional write advances the row version.
	require.NoError(t, store.ParkTurnSuspension(ctx, stale))
	current, ok, err := store.GetTurnSuspension(ctx, "sess-version", "turn-version")
	require.NoError(t, err)
	require.True(t, ok)
	require.EqualValues(t, 2, current.Version)

	// The stale snapshot must not overwrite the newer row.
	stale.ObligationIDs = append(stale.ObligationIDs, "batch-stale")
	applied, err = ParkTurnSuspensionVersioned(ctx, store, stale)
	require.NoError(t, err)
	require.False(t, applied, "stale version must fail closed")
	afterConflict, ok, err := store.GetTurnSuspension(ctx, "sess-version", "turn-version")
	require.NoError(t, err)
	require.True(t, ok)
	require.NotContains(t, afterConflict.ObligationIDs, "batch-stale")

	// The fresh snapshot succeeds and advances the version again.
	current.ObligationIDs = append(current.ObligationIDs, "batch-current")
	applied, err = ParkTurnSuspensionVersioned(ctx, store, current)
	require.NoError(t, err)
	require.True(t, applied)
	require.EqualValues(t, 3, current.Version)

	// Zero-version insert must not replace an existing row.
	insert := *current
	insert.Version = 0
	insert.ObligationIDs = []string{"batch-insert"}
	applied, err = ParkTurnSuspensionVersioned(ctx, store, &insert)
	require.NoError(t, err)
	require.False(t, applied)
}

func TestAppendTurnSuspensionObligation(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteBatchStore(&StoreConfig{Path: filepath.Join(t.TempDir(), "batches.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	record, firstPark, changed, err := AppendTurnSuspensionObligation(
		ctx, store, "sess-append", "turn-append", "ep-append", "sess-append",
		AgentSessionObligationID("child-append"), false,
	)
	require.NoError(t, err)
	require.NotNil(t, record)
	require.True(t, firstPark)
	require.True(t, changed)
	require.EqualValues(t, 1, record.Version)

	// Duplicate park without restart is idempotent and does not bump version.
	record, firstPark, changed, err = AppendTurnSuspensionObligation(
		ctx, store, "sess-append", "turn-append", "ep-append", "sess-append",
		AgentSessionObligationID("child-append"), false,
	)
	require.NoError(t, err)
	require.NotNil(t, record)
	require.False(t, firstPark)
	require.False(t, changed)
	require.EqualValues(t, 1, record.Version)
	require.Equal(t, 0, record.Epoch)

	// A triggered follow-up re-engages the same child and starts a new segment.
	record, firstPark, changed, err = AppendTurnSuspensionObligation(
		ctx, store, "sess-append", "turn-append", "ep-append", "sess-append",
		AgentSessionObligationID("child-append"), true,
	)
	require.NoError(t, err)
	require.NotNil(t, record)
	require.False(t, firstPark)
	require.True(t, changed)
	require.Equal(t, 1, record.Epoch)
	require.EqualValues(t, 2, record.Version)
}

// TestSQLiteBatchStoreTurnSuspensionRoundTrip covers the §6.12 parked-state
// ledger: write, read back, idempotent re-park (one row), clear, and survival
// across a store reopen (the restart precondition behind AC-C0-1c).
func TestSQLiteBatchStoreTurnSuspensionRoundTrip(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "batches.db")
	store, err := NewSQLiteBatchStore(&StoreConfig{Path: path})
	if err != nil {
		t.Fatalf("NewSQLiteBatchStore: %v", err)
	}

	parkedAt := time.Now().UTC().Truncate(time.Millisecond)
	window := parkedAt.Add(30 * time.Second)
	record := &TurnSuspension{
		TurnID:              "turn-1",
		EpisodeID:           "ep-1",
		SessionID:           "sess-1",
		RootScopeID:         "sess-1",
		ObligationIDs:       []string{"batch-1", AgentSessionObligationID("child-1"), TeamObligationID("team-1")},
		ObligationPolicies:  map[string]FinalizationPolicy{AgentSessionObligationID("child-1"): FinalizationPolicyDetached},
		ParkedAt:            parkedAt,
		DecisionWindowUntil: window,
	}
	if err := store.ParkTurnSuspension(ctx, record); err != nil {
		t.Fatalf("ParkTurnSuspension: %v", err)
	}

	got, ok, err := store.GetTurnSuspension(ctx, "sess-1", "turn-1")
	if err != nil || !ok {
		t.Fatalf("GetTurnSuspension = (%v, %v), want a record", ok, err)
	}
	if len(got.ObligationIDs) != 3 || got.ObligationIDs[0] != "batch-1" {
		t.Fatalf("obligation ids = %v, want the parked set", got.ObligationIDs)
	}
	if batches := got.ObligationBatchIDs(); len(batches) != 1 || batches[0] != "batch-1" {
		t.Fatalf("batch ids = %v, want [batch-1]", batches)
	}
	if got.RootScopeID != "sess-1" {
		t.Fatalf("root scope = %q, want sess-1", got.RootScopeID)
	}
	if got.EpisodeID != "ep-1" {
		t.Fatalf("episode = %q, want ep-1", got.EpisodeID)
	}
	if policy := got.PolicyForObligation(AgentSessionObligationID("child-1")); policy != FinalizationPolicyDetached {
		t.Fatalf("child-1 policy = %q, want detached", policy)
	}
	if policy := got.PolicyForObligation("batch-1"); policy != FinalizationPolicyRequired {
		t.Fatalf("undeclared policy must stay required, got %q", policy)
	}
	if !got.ParkedAt.Equal(parkedAt) {
		t.Fatalf("parked at = %v, want %v", got.ParkedAt, parkedAt)
	}
	if !got.DecisionWindowUntil.Equal(window) {
		t.Fatalf("decision window = %v, want %v", got.DecisionWindowUntil, window)
	}
	if got.ResultsConsumed {
		t.Fatal("a newly parked record must start with results_consumed=false")
	}

	markResultsConsumedForTest(t, store, "sess-1", "turn-1")
	got, ok, err = store.GetTurnSuspension(ctx, "sess-1", "turn-1")
	if err != nil || !ok {
		t.Fatalf("GetTurnSuspension after consume = (%v, %v), want a record", ok, err)
	}
	if !got.ResultsConsumed {
		t.Fatal("the identity-fenced receipt must persist the durable gate")
	}
	markResultsConsumedForTest(t, store, "sess-1", "turn-1")

	// Re-parking the same turn (retry after a crash) overwrites, never duplicates.
	if err := store.ParkTurnSuspension(ctx, record); err != nil {
		t.Fatalf("ParkTurnSuspension(re-park): %v", err)
	}
	got, ok, err = store.GetTurnSuspension(ctx, "sess-1", "turn-1")
	if err != nil || !ok {
		t.Fatalf("GetTurnSuspension after re-park = (%v, %v), want a record", ok, err)
	}
	if got.ResultsConsumed {
		t.Fatal("a re-park carrying a new/unconsumed record must reset results_consumed")
	}
	markResultsConsumedForTest(t, store, "sess-1", "turn-1")
	sqliteStore, okCast := store.(*sqliteBatchStore)
	if !okCast {
		t.Fatalf("store type = %T, want *sqliteBatchStore", store)
	}
	var rows int
	if err := sqliteStore.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM turn_suspensions WHERE session_id = ? AND turn_id = ?`,
		"sess-1", "turn-1").Scan(&rows); err != nil {
		t.Fatalf("count turn_suspensions: %v", err)
	}
	if rows != 1 {
		t.Fatalf("turn_suspensions rows = %d, want 1 (idempotent park)", rows)
	}

	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	reopened, err := NewSQLiteBatchStore(&StoreConfig{Path: path})
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer reopened.Close()

	reread, ok, err := reopened.GetTurnSuspension(ctx, "sess-1", "turn-1")
	if err != nil || !ok {
		t.Fatalf("GetTurnSuspension after reopen = (%v, %v), want a record", ok, err)
	}
	if len(reread.ObligationIDs) != 3 || reread.ObligationIDs[2] != TeamObligationID("team-1") {
		t.Fatalf("reopened obligation ids = %v, want the parked set", reread.ObligationIDs)
	}
	if !reread.ResultsConsumed {
		t.Fatal("results_consumed must survive a store reopen")
	}

	if err := reopened.ClearTurnSuspension(ctx, "sess-1", "turn-1"); err != nil {
		t.Fatalf("ClearTurnSuspension: %v", err)
	}
	if _, ok, err := reopened.GetTurnSuspension(ctx, "sess-1", "turn-1"); err != nil || ok {
		t.Fatalf("GetTurnSuspension after clear = (%v, %v), want no record", ok, err)
	}
	// Clearing an absent record is not an error.
	if err := reopened.ClearTurnSuspension(ctx, "sess-1", "turn-1"); err != nil {
		t.Fatalf("ClearTurnSuspension(absent): %v", err)
	}
}

// TestSQLiteBatchStoreTurnSuspensionRejectsIncompleteRecord guards the primary
// key: a record without session/turn cannot be resumed and must be rejected
// instead of silently parked under a blank key.
func TestSQLiteBatchStoreTurnSuspensionRejectsIncompleteRecord(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteBatchStore(nil)
	if err != nil {
		t.Fatalf("NewSQLiteBatchStore: %v", err)
	}
	defer store.Close()

	if err := store.ParkTurnSuspension(ctx, nil); err == nil {
		t.Fatal("nil record must be rejected")
	}
	if err := store.ParkTurnSuspension(ctx, &TurnSuspension{SessionID: "sess-1"}); err == nil {
		t.Fatal("a record without turn_id must be rejected")
	}
	if _, ok, err := store.GetTurnSuspension(ctx, "", "turn-1"); err != nil || ok {
		t.Fatalf("blank session must read as absent, got (%v, %v)", ok, err)
	}
}

// TestSQLiteBatchStoreListAllTurnSuspensions pins the store-wide read the
// periodic settlement sweep depends on: records of every session must be
// visible from one call, because the sweep exists for sessions whose terminal
// wake never arrived and has no session id to enumerate with.
func TestSQLiteBatchStoreListAllTurnSuspensions(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteBatchStore(&StoreConfig{Path: filepath.Join(t.TempDir(), "sweep.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	for _, record := range []*TurnSuspension{
		{TurnID: "turn-a", SessionID: "sess-a", RootScopeID: "sess-a", ObligationIDs: []string{"batch-1", "task-1"}},
		{TurnID: "turn-b", SessionID: "sess-a", RootScopeID: "sess-a", ObligationIDs: []string{"batch-2"}},
		{TurnID: "turn-c", SessionID: "sess-b", RootScopeID: "sess-b", ObligationIDs: []string{"batch-3"}},
	} {
		require.NoError(t, store.ParkTurnSuspension(ctx, record))
	}

	oneSession, err := store.ListTurnSuspensions(ctx, "sess-a")
	require.NoError(t, err)
	require.Len(t, oneSession, 2, "the per-session read keeps its scope")

	all, err := store.ListAllTurnSuspensions(ctx)
	require.NoError(t, err)
	require.Len(t, all, 3, "the sweep read must span sessions")
	sessions := make(map[string]string, len(all))
	for _, record := range all {
		sessions[record.TurnID] = record.SessionID
	}
	require.Equal(t, "sess-a", sessions["turn-a"])
	require.Equal(t, "sess-a", sessions["turn-b"])
	require.Equal(t, "sess-b", sessions["turn-c"])
}

// A trigger deterministically installs the next owner's lease at the park write
// boundary. Parking must not follow its payload write with an unfenced state
// projection that erases that owner. This guards both insert and repark paths.
func TestParkTurnDoesNotOverwriteLeaseAfterPayloadWrite(t *testing.T) {
	for _, versioned := range []bool{false, true} {
		for _, repark := range []bool{false, true} {
			name := "upsert-insert"
			if versioned {
				name = "cas-insert"
			}
			if repark {
				name += "-repark"
			}
			t.Run(name, func(t *testing.T) {
				ctx := context.Background()
				store := openTurnStateStore(t, "atomic-park.db")
				record := &TurnSuspension{SessionID: "parent", TurnID: "turn", EpisodeID: "episode", ParkedAt: Now()}
				if repark {
					require.NoError(t, store.ParkTurnSuspension(ctx, record))
					var err error
					record, _, err = store.GetTurn(ctx, "parent", "turn")
					require.NoError(t, err)
				}
				db, err := store.(*sqliteBatchStore).dbc(ctx)
				require.NoError(t, err)
				edge := "INSERT"
				if repark {
					edge = "UPDATE OF version"
				}
				_, err = db.ExecContext(ctx, `CREATE TRIGGER lease_at_park_boundary AFTER `+edge+` ON turn_suspensions
				WHEN NEW.status = 'parked' BEGIN
				 UPDATE turn_suspensions SET status = 'delivering', lease_owner = 'next-owner',
				 lease_until = '2099-01-01T00:00:00Z', version = version + 1
				 WHERE session_id = NEW.session_id AND turn_id = NEW.turn_id;
				END`)
				require.NoError(t, err)
				if versioned {
					written, err := store.(TurnSuspensionVersionStore).ParkTurnSuspensionIfMatch(ctx, record)
					require.NoError(t, err)
					require.True(t, written)
				} else {
					require.NoError(t, store.ParkTurnSuspension(ctx, record))
				}
				after, found, err := store.GetTurn(ctx, "parent", "turn")
				require.NoError(t, err)
				require.True(t, found)
				require.Equal(t, TurnStatusDelivering, after.Status)
				require.Equal(t, "next-owner", after.LeaseOwner)
				require.False(t, after.LeaseUntil.IsZero())
			})
		}
	}
}
