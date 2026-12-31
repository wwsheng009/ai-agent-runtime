package runtimeapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/background"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/executor"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
)

func TestGetBackgroundJobIncludesRestartPolicy(t *testing.T) {
	tempDir := t.TempDir()
	logDir := filepath.Join(tempDir, "logs")
	// 同一 tick 内的两次测试曾得到同一个 DSN（时间格式化的小数位不代表
	// 真实时钟分辨率），改用 uuid 保证每个 handler 独占一个内存库。
	storeDSN := "file:background-handler-test-" + uuid.NewString() + "?mode=memory&cache=shared"

	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	config := runtimecfg.DefaultRuntimeConfig()
	config.Background.StoreDSN = storeDSN
	config.Background.LogDir = logDir
	handler.SetRuntimeConfig(config, "")

	manager := handler.getBackgroundManager(config)
	require.NotNil(t, manager)

	job, err := manager.SubmitShell(context.Background(), "session-1", background.BackgroundTaskArgs{
		Command:       "echo ok",
		RestartPolicy: background.RestartPolicyRerun,
	})
	require.NoError(t, err)
	require.NotNil(t, job)

	router := mux.NewRouter()
	handler.RegisterRoutes(router)

	req := httptest.NewRequest(http.MethodGet, "/api/runtime/background/jobs/"+job.ID, nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var resp struct {
		Job background.Job `json:"job"`
	}
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&resp))
	require.Equal(t, job.ID, resp.Job.ID)
	require.Equal(t, background.RestartPolicyRerun, resp.Job.RestartPolicy)
}

func TestBackgroundJobInputCloseDrainsThroughEOF(t *testing.T) {
	command := `while IFS= read -r line; do printf 'echo:%s\n' "$line"; done; echo after-eof; exit 7`
	switch executor.DefaultUserShell().Type {
	case executor.ShellTypePowerShell, executor.ShellTypePwsh:
		command = `while ($null -ne ($line = [Console]::ReadLine())) { Write-Output ("echo:" + $line) }; echo after-eof; exit 7`
	case executor.ShellTypeCmd:
		t.Skip("interactive stdin echo is not portable under cmd.exe")
	}
	root := t.TempDir()
	config := runtimecfg.DefaultRuntimeConfig()
	config.Sessions.Dir = filepath.Join(root, "sessions")
	config.Background.StorePath = filepath.Join(root, "jobs.sqlite")
	config.Background.LogDir = filepath.Join(root, "logs")
	handler := NewHandler(nil, nil, nil)
	handler.SetRuntimeConfig(config, filepath.Join(root, "runtime.yaml"))
	t.Cleanup(func() { closeHandlerPersistenceStoresForTest(handler) })
	manager := handler.getBackgroundManager(config)
	require.NotNil(t, manager)
	job, err := manager.OpenTerminal(t.Context(), "rest-close", background.TerminalOpenArgs{Command: command})
	require.NoError(t, err)
	router := mux.NewRouter()
	handler.RegisterRoutes(router)
	url := "/api/runtime/background/jobs/" + job.ID
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, url+"/input",
		strings.NewReader(`{"chars":"last\n","close_stdin":true,"yield_time_ms":250}`)))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var input struct {
		Exchange background.TerminalReadResult `json:"exchange"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &input))
	got := input.Exchange
	require.Equal(t, job.ID, got.JobID)
	require.Equal(t, "echo:last\nafter-eof", strings.TrimSpace(strings.ReplaceAll(got.Output, "\r\n", "\n")))
	require.Equal(t, "completed", got.Status)
	require.Equal(t, "exit", got.WaitCondition)
	require.True(t, got.Exited)
	require.NotNil(t, got.ExitCode)
	require.Equal(t, 7, *got.ExitCode)
	require.EqualValues(t, len(got.Output), got.NextOffset)

	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, fmt.Sprintf("%s/output?offset=%d", url, got.NextOffset), nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var tail struct {
		Output background.TaskOutputResult `json:"output"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &tail))
	require.Empty(t, tail.Output.Output)
	require.Equal(t, got.NextOffset, tail.Output.TotalOutputBytes)
	require.Equal(t, got.ExitCode, tail.Output.ExitCode)
	// Plain GET does not perform the broker's wait operation.
	require.NotContains(t, rec.Body.String(), `"wait_condition"`)
	require.NotContains(t, rec.Body.String(), `"waited_ms"`)
}

func TestBackgroundJobControlEndpoints(t *testing.T) {
	ctx := context.Background()
	tempDir := t.TempDir()
	storeDSN := "file:background-control-test-" + uuid.NewString() + "?mode=memory&cache=shared"

	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	config := runtimecfg.DefaultRuntimeConfig()
	config.Background.StoreDSN = storeDSN
	config.Background.LogDir = filepath.Join(tempDir, "logs")
	config.Background.MaxConcurrentJobs = 1
	handler.SetRuntimeConfig(config, "")

	manager := handler.getBackgroundManager(config)
	require.NotNil(t, manager)
	// t.TempDir cleanup runs before any implicit handler teardown. Close the
	// manager first so its worker has released the per-job log handle and the
	// directory can be removed on Windows.
	t.Cleanup(func() { _ = manager.Close() })

	router := mux.NewRouter()
	handler.RegisterRoutes(router)

	// Occupy the single slot so the second job stays queued and controllable.
	blocker, err := manager.SubmitShell(ctx, "session-control", background.BackgroundTaskArgs{
		Command: controlTestDelayCommand(3),
	})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		job, getErr := manager.GetJob(ctx, blocker.ID)
		return getErr == nil && job != nil && job.Status == background.StatusRunning
	}, 20*time.Second, 100*time.Millisecond)

	queued, err := manager.SubmitShell(ctx, "session-control", background.BackgroundTaskArgs{
		Command: "echo queued",
	})
	require.NoError(t, err)

	post := func(id, action string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/runtime/background/jobs/"+id+"/"+action, nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	decodeJob := func(rec *httptest.ResponseRecorder) background.Job {
		var resp struct {
			Job background.Job `json:"job"`
		}
		require.NoError(t, json.NewDecoder(rec.Body).Decode(&resp))
		return resp.Job
	}

	rec := post(queued.ID, "pause")
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, background.StatusPaused, decodeJob(rec).Status)
	require.Equal(t, http.StatusOK, post(queued.ID, "pause").Code, "pause is idempotent")

	rec = post(queued.ID, "resume")
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, background.StatusPending, decodeJob(rec).Status)

	rec = post(queued.ID, "abandon")
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, background.StatusAbandoned, decodeJob(rec).Status)
	require.Equal(t, http.StatusConflict, post(queued.ID, "resume").Code)

	rec = post(queued.ID, "requeue")
	require.Equal(t, http.StatusOK, rec.Code)
	var requeueResp struct {
		Job          background.Job `json:"job"`
		RequeuedFrom string         `json:"requeued_from"`
	}
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&requeueResp))
	require.Equal(t, queued.ID, requeueResp.RequeuedFrom)
	require.NotEqual(t, queued.ID, requeueResp.Job.ID)

	// Running jobs are cancel-only: pause / abandon / requeue all conflict.
	require.Equal(t, http.StatusConflict, post(blocker.ID, "pause").Code)
	require.Equal(t, http.StatusConflict, post(blocker.ID, "abandon").Code)
	require.Equal(t, http.StatusConflict, post(blocker.ID, "requeue").Code)
	require.Equal(t, http.StatusNotFound, post("job_missing", "pause").Code)

	_, _ = manager.CancelJob(ctx, blocker.ID)
}

func controlTestDelayCommand(seconds int) string {
	if runtime.GOOS == "windows" {
		return fmt.Sprintf(`powershell -NoProfile -Command "Start-Sleep -Seconds %d"`, seconds)
	}
	return fmt.Sprintf("sleep %d", seconds)
}
