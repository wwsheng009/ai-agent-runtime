package usageanalytics

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRecentModelRequestCounts(t *testing.T) {
	s, err := Open(Config{Path: filepath.Join(t.TempDir(), "usage.sqlite")})
	require.NoError(t, err)
	defer s.Close()
	_, err = s.db.Exec(`INSERT INTO usage_requests
		(llm_request_id, session_id, provider, model, success, step, started_at_unix_nano) VALUES
		('old', 's', 'p', 'm', 1, 1, 1),
		('a', 's', 'p', 'm', 1, 2, 2),
		('b', 's', 'q', 'm', 1, 1, 3),
		('c', 's', 'p', 'm', 1, 3, 4),
		('other', 'child', 'p', 'm', 1, 1, 5),
		('summary', 's', 'p', 'm', 1, 0, 6),
		('failed', 's', 'p', 'm', 0, 1, 7)`)
	require.NoError(t, err)
	counts, err := s.RecentModelRequestCounts("s", 3)
	require.NoError(t, err)
	require.ElementsMatch(t, []ModelRequestCount{{"p", "m", 2}, {"q", "m", 1}}, counts)
}
