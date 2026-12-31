package commands

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
	runtimellm "github.com/wwsheng009/ai-agent-runtime/internal/llm"
)

func TestRuntimeHTTPExplicitCaptureIsRedactedAndExpires(t *testing.T) {
	now := time.Now()
	dir := t.TempDir()
	b := httpLogBudget{debugUntil: now.Add(httpBodyWindow)}
	seq := 0
	write := func(event runtimellm.HTTPDebugEvent, at time.Time) runtimeHTTPArtifactEnvelope {
		t.Helper()
		seq++
		path := filepath.Join(dir, fmt.Sprintf("%03d_%s_runtime.json", seq, event.Phase))
		ok, err := b.write(path, buildRuntimeHTTPArtifactEnvelope(seq, event), event, true, at)
		require.NoError(t, err)
		require.True(t, ok)
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		require.NotContains(t, string(data), "sensitive-value")
		var envelope runtimeHTTPArtifactEnvelope
		require.NoError(t, json.Unmarshal(data, &envelope))
		return envelope
	}
	const body = `{"messages":[{"content":"visible","api_key":"sensitive-value"},{"content":"password=sensitive-value"}],"headers":{"custom":"sensitive-value"}}`
	event := runtimellm.HTTPDebugEvent{Phase: "request", RequestBodyRaw: []byte(body), RequestBodyBytes: len(body)}
	got := write(event, now)
	require.Equal(t, "redacted", got.BodyCapture)
	require.Contains(t, string(got.BodyJSON), "visible")
	require.False(t, got.BodyTruncated)
	require.Equal(t, len(got.BodyJSON), got.BodyCapturedBytes)
	require.Equal(t, body, string(event.RequestBodyRaw))
	large := `{"a_token":"sensitive-value","content":"` + strings.Repeat("正文", 10000) + `"}`
	got = write(runtimellm.HTTPDebugEvent{Phase: "response", ResponseBodyRaw: []byte(large)}, now)
	require.True(t, got.BodyTruncated)
	require.True(t, utf8.ValidString(got.BodyText))
	require.Equal(t, len(got.BodyText), got.BodyCapturedBytes)
	require.LessOrEqual(t, got.BodyCapturedBytes, aicliRuntimeHTTPDebugBodyLimit)
	require.Contains(t, got.BodyText, "[redacted]")
	require.Empty(t, got.BodyJSON)
	require.Equal(t, "empty", write(runtimellm.HTTPDebugEvent{Phase: "request"}, now).BodyCapture)
	require.Equal(t, "unsupported", write(runtimellm.HTTPDebugEvent{Phase: "response", ResponseBodyRaw: []byte("data: sensitive-value\n\n")}, now).BodyCapture)
	require.Equal(t, "incomplete", write(runtimellm.HTTPDebugEvent{Phase: "request", RequestBody: "sensitive-value"}, now).BodyCapture)
	got = write(event, b.debugUntil)
	require.Equal(t, "expired", got.BodyCapture)
	require.Zero(t, got.BodyCapturedBytes)
}

func seedHTTPLog(t *testing.T, root, id, status string, at time.Time) string {
	t.Helper()
	base := filepath.Join(root, "2026", "11", "30", id)
	dir := filepath.Join(base, "http")
	require.NoError(t, os.MkdirAll(dir, 0700))
	require.NoError(t, os.MkdirAll(filepath.Join(base, "chat"), 0700))
	write := func(path string, value any) {
		t.Helper()
		data, err := json.Marshal(value)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, data, 0600))
		require.NoError(t, os.Chtimes(path, at, at))
	}
	write(filepath.Join(base, "chat", "chat.json"), map[string]any{
		"session_id": id, "status": status, "end_time": at, "last_observed_at": at,
	})
	path := filepath.Join(dir, "001_retry_runtime.json")
	write(path, map[string]any{"phase": "retry", "captured_at": at, "sequence": 1})
	require.NoError(t, os.Chtimes(dir, at, at))
	return path
}

func TestRuntimeHTTPConcurrentSessionsShareBudget(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	b := httpLogBudget{debugUntil: now.Add(httpBodyWindow)}
	event := runtimellm.HTTPDebugEvent{Phase: "request", RequestBodyRaw: []byte(`{"text":"body"}`)}
	envelope := buildRuntimeHTTPArtifactEnvelope(1, event)
	write := func(i int) (bool, error) {
		path := filepath.Join(root, "2026", "12", fmt.Sprintf("%02d", i+1), "session", "http", "001_request_runtime.json")
		return b.write(path, envelope, event, true, now)
	}
	ok, err := write(0)
	require.NoError(t, err)
	require.True(t, ok)
	u := b.roots[root]
	require.NotNil(t, u)
	u.bytes = httpLogBodyBudget - 1
	ok, err = write(1)
	require.NoError(t, err)
	require.True(t, ok)
	data, err := os.ReadFile(filepath.Join(root, "2026", "12", "02", "session", "http", "001_request_runtime.json"))
	require.NoError(t, err)
	require.Contains(t, string(data), `"body_capture":"budget"`)
	require.NotContains(t, string(data), "body_json")
	u.bytes = httpLogMaxBytes - int64(len(data))
	var wg sync.WaitGroup
	var results [10]bool
	var errs [10]error
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = write(i + 2)
		}(i)
	}
	wg.Wait()
	written := 0
	for i, ok := range results {
		require.NoError(t, errs[i])
		if ok {
			written++
		}
	}
	require.Equal(t, 1, written)
	require.Equal(t, int64(httpLogMaxBytes), u.bytes)
}

func TestRuntimeHTTPRetentionRequiresOldMatchingTerminalLog(t *testing.T) {
	root := t.TempDir()
	now := time.Now().Truncate(time.Second)
	cutoff := now.Add(-7 * 24 * time.Hour)
	old := cutoff.Add(-time.Hour)
	closed := seedHTTPLog(t, root, "closed", "completed", old)
	failed := seedHTTPLog(t, root, "failed", "failed", old)
	active := seedHTTPLog(t, root, "resumed", "completed", old)
	running := seedHTTPLog(t, root, "running", "active", old)
	boundary := seedHTTPLog(t, root, "boundary", "completed", cutoff)
	invalid := seedHTTPLog(t, root, "invalid", "completed", old)
	touched := seedHTTPLog(t, root, "touched", "completed", old)
	require.NoError(t, os.Chtimes(touched, now, now))
	require.NoError(t, os.WriteFile(invalid, []byte(`{"phase":"retry"}`), 0600))
	require.NoError(t, os.Chtimes(invalid, old, old))
	require.NoError(t, os.Chtimes(filepath.Dir(invalid), old, old))
	export := filepath.Join(filepath.Dir(closed), "export.json")
	require.NoError(t, os.WriteFile(export, []byte(`{}`), 0600))
	require.NoError(t, os.Chtimes(export, old, old))
	require.NoError(t, os.Chtimes(filepath.Dir(closed), old, old))
	wrongOwner := seedHTTPLog(t, root, "original", "completed", old)
	parent := filepath.Dir(filepath.Dir(wrongOwner))
	moved := filepath.Join(filepath.Dir(parent), "renamed")
	require.NoError(t, os.Rename(parent, moved))
	b := new(httpLogBudget)
	write := func(seq int, at time.Time) {
		t.Helper()
		event := runtimellm.HTTPDebugEvent{Phase: "response"}
		path := filepath.Join(filepath.Dir(active), fmt.Sprintf("%03d_response_runtime.json", seq))
		ok, err := b.write(path, buildRuntimeHTTPArtifactEnvelope(seq, event), event, false, at)
		require.NoError(t, err)
		require.True(t, ok)
	}
	write(2, now)
	require.NoFileExists(t, closed)
	require.NoFileExists(t, failed)
	for _, path := range []string{active, running, boundary, touched, invalid, export, filepath.Join(moved, "http", filepath.Base(wrongOwner))} {
		require.FileExists(t, path)
	}
	require.Equal(t, 2, b.roots[root].dirs[filepath.Dir(active)].files)
	added := seedHTTPLog(t, root, "later", "completed", old)
	write(3, now.Add(time.Minute))
	require.FileExists(t, added)
	write(4, now.Add(httpLogRefresh))
	require.NoFileExists(t, added)
	require.NoFileExists(t, boundary)
	require.FileExists(t, active)
}

func TestRuntimeHTTPRetentionNeverOverwritesOrFollowsLinkedSession(t *testing.T) {
	root, external := t.TempDir(), t.TempDir()
	now := time.Now()
	original := seedHTTPLog(t, external, "unrelated", "completed", now.Add(-8*24*time.Hour))
	day := filepath.Join(root, "2026", "11", "30")
	require.NoError(t, os.MkdirAll(day, 0700))
	if err := os.Symlink(filepath.Dir(filepath.Dir(original)), filepath.Join(day, "unrelated")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	b := new(httpLogBudget)
	event := runtimellm.HTTPDebugEvent{Phase: "request"}
	write := func(id string) (bool, error) {
		path := filepath.Join(day, id, "http", "001_request_runtime.json")
		return b.write(path, buildRuntimeHTTPArtifactEnvelope(1, event), event, false, now)
	}
	ok, err := write("active")
	require.NoError(t, err)
	require.True(t, ok)
	_, err = write("active")
	require.ErrorIs(t, err, os.ErrExist)
	_, err = write("unrelated")
	require.Error(t, err)
	require.FileExists(t, original)
}
