package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/memoryconfig"
)

// isolateWebHome 把用户层 runtime.yaml 的解析固定到同一个临时 HOME：
// agentconfig 层栈、aiclipaths 发现和 os.UserHomeDir 必须看到同一目录，
// 否则“用户层继承”测试会因为两个隐藏 HOME 而失真。
func isolateWebHome(t *testing.T) string {
	t.Helper()
	previous := agentconfig.UserHomeDirForTest()
	t.Cleanup(func() { agentconfig.SetUserHomeDirForTest(previous) })
	home := t.TempDir()
	agentconfig.SetUserHomeDirForTest(func() (string, error) { return home, nil })
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv(agentconfig.SystemPresetDirEnv, filepath.Join(t.TempDir(), "absent-system-presets"))
	return home
}

func TestHandleChatWebAPIConfigMemoryReadsAndSavesRuntimeYAML(t *testing.T) {
	isolateWebPresetEnv(t)
	resetChatRuntimeConfigCacheForTest()
	t.Cleanup(resetChatRuntimeConfigCacheForTest)

	workspace := t.TempDir()
	t.Chdir(workspace)
	require.NoError(t, os.MkdirAll(filepath.Join(workspace, ".aicli"), 0o755))
	runtimePath := filepath.Join(workspace, ".aicli", "runtime.yaml")
	require.NoError(t, os.WriteFile(runtimePath, []byte(`# keep this comment
memory:
  mode: on
  tools:
    enabled: true
    allowForget: true
  generation:
    enabled: true
    trigger: session_end
    provider: initial-provider
    model: initial-model
    reasoningEffort: low
  consolidation:
    enabled: true
  dreaming:
    enabled: false
`), 0o644))

	session := newWebTestSession()
	session.WorkspaceAnchor = workspace
	session.Config = &agentconfig.Config{
		Providers: agentconfig.ProvidersConfig{Items: map[string]agentconfig.Provider{
			"alt": {
				Enabled:         true,
				DefaultModel:    "alt-default",
				SupportedModels: []string{"alt-default", "alt-2"},
			},
		}},
	}
	withWebTestSession(t, session)

	getRec := httptest.NewRecorder()
	HandleChatWebAPIConfigMemory(getRec, httptest.NewRequest(http.MethodGet, "/web/api/config/memory", nil))
	require.Equal(t, http.StatusOK, getRec.Code, getRec.Body.String())
	var getBody struct {
		Memory struct {
			Mode  string `json:"mode"`
			Tools struct {
				Enabled bool `json:"enabled"`
			} `json:"tools"`
			Generation struct {
				Provider        string `json:"provider"`
				Model           string `json:"model"`
				ReasoningEffort string `json:"reasoning_effort"`
			} `json:"generation"`
		} `json:"memory"`
		MemoryConfigPath string `json:"memory_config_path"`
		Providers        []struct {
			Name   string   `json:"name"`
			Models []string `json:"models"`
		} `json:"providers"`
	}
	require.NoError(t, json.Unmarshal(getRec.Body.Bytes(), &getBody))
	require.Equal(t, "on", getBody.Memory.Mode)
	require.True(t, getBody.Memory.Tools.Enabled)
	require.Equal(t, "initial-provider", getBody.Memory.Generation.Provider)
	require.Equal(t, "initial-model", getBody.Memory.Generation.Model)
	require.Equal(t, "low", getBody.Memory.Generation.ReasoningEffort)
	require.Equal(t, runtimePath, filepath.Clean(getBody.MemoryConfigPath))
	require.NotEmpty(t, getBody.Providers)

	postBody := map[string]interface{}{
		"mode": "shadow",
		"tools": map[string]interface{}{
			"enabled": false,
		},
		"generation": map[string]interface{}{
			"provider": "alt", "model": "alt-2", "reasoning_effort": "high",
		},
		"consolidation": map[string]interface{}{
			"provider": "alt", "model": "", "reasoning_effort": "medium",
		},
		"dreaming": map[string]interface{}{
			"provider": "alt", "model": "alt-default", "reasoning_effort": "",
		},
	}
	raw, err := json.Marshal(postBody)
	require.NoError(t, err)
	postRec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/web/api/config/memory", strings.NewReader(string(raw)))
	req.Header.Set("Content-Type", "application/json")
	HandleChatWebAPIConfigMemory(postRec, req)
	require.Equal(t, http.StatusOK, postRec.Code, postRec.Body.String())
	require.Contains(t, postRec.Body.String(), `"status":"ok"`)
	require.Contains(t, postRec.Body.String(), `"changed":true`)

	saved, err := os.ReadFile(runtimePath)
	require.NoError(t, err)
	savedText := string(saved)
	require.Contains(t, savedText, "# keep this comment")
	require.Contains(t, savedText, "mode: shadow")
	require.Contains(t, savedText, "trigger: session_end")
	require.Contains(t, savedText, "provider: alt")
	require.Contains(t, savedText, "model: alt-2")
	require.Contains(t, savedText, "reasoningEffort: high")
	require.Contains(t, savedText, "enabled: false")
	require.Contains(t, savedText, "allowForget: true")
	overlay, err := memoryconfig.ReadOverlayFile(runtimePath)
	require.NoError(t, err)
	require.NotNil(t, overlay.Tools)
	require.NotNil(t, overlay.Tools.Enabled)
	require.False(t, *overlay.Tools.Enabled)

	// Explicit empty provider clears the workspace override while omitted
	// fields stay untouched.
	clearRec := httptest.NewRecorder()
	clearReq := httptest.NewRequest(http.MethodPost, "/web/api/config/memory",
		strings.NewReader(`{"generation":{"provider":""}}`))
	HandleChatWebAPIConfigMemory(clearRec, clearReq)
	require.Equal(t, http.StatusOK, clearRec.Code, clearRec.Body.String())
	getRec = httptest.NewRecorder()
	HandleChatWebAPIConfigMemory(getRec, httptest.NewRequest(http.MethodGet, "/web/api/config/memory", nil))
	require.NoError(t, json.Unmarshal(getRec.Body.Bytes(), &getBody))
	require.Empty(t, getBody.Memory.Generation.Provider)
	require.Equal(t, "alt-2", getBody.Memory.Generation.Model)
	require.Equal(t, "shadow", getBody.Memory.Mode)
	require.False(t, getBody.Memory.Tools.Enabled, "omitted tools stays unchanged")

	// Invalid control characters are rejected before writing.
	badRec := httptest.NewRecorder()
	badReq := httptest.NewRequest(http.MethodPost, "/web/api/config/memory",
		strings.NewReader(`{"generation":{"provider":"bad\nvalue"}}`))
	HandleChatWebAPIConfigMemory(badRec, badReq)
	require.Equal(t, http.StatusBadRequest, badRec.Code)
}

// TestHandleChatWebAPIConfigMemoryInheritsUserRuntimeLayer 验证 memory.mode
// 与 provider 路由都从合并后的 .aicli runtime.yaml 读取：用户层
// ~/.aicli/runtime.yaml 是基线，项目层只覆盖自己写出的键。没有项目层时，
// 首次保存会写入用户层。
func TestHandleChatWebAPIConfigMemoryInheritsUserRuntimeLayer(t *testing.T) {
	resetChatRuntimeConfigCacheForTest()
	t.Cleanup(resetChatRuntimeConfigCacheForTest)

	home := isolateWebHome(t)
	workspace := t.TempDir()
	t.Chdir(workspace)
	userRuntimePath := filepath.Join(home, ".aicli", "runtime.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(userRuntimePath), 0o755))
	require.NoError(t, os.WriteFile(userRuntimePath, []byte(`# user layer
memory:
  mode: shadow
  tools:
    enabled: true
  generation:
    enabled: true
    trigger: session_end
    provider: user-provider
    model: user-model
    reasoningEffort: medium
`), 0o644))

	session := newWebTestSession()
	session.WorkspaceAnchor = workspace
	session.Config = &agentconfig.Config{}
	withWebTestSession(t, session)

	getRec := httptest.NewRecorder()
	HandleChatWebAPIConfigMemory(getRec, httptest.NewRequest(http.MethodGet, "/web/api/config/memory", nil))
	require.Equal(t, http.StatusOK, getRec.Code, getRec.Body.String())
	var body struct {
		Memory struct {
			Mode  string `json:"mode"`
			Tools struct {
				Enabled bool `json:"enabled"`
			} `json:"tools"`
			Generation struct {
				Provider string `json:"provider"`
				Model    string `json:"model"`
			} `json:"generation"`
		} `json:"memory"`
		MemoryConfigPath string `json:"memory_config_path"`
	}
	require.NoError(t, json.Unmarshal(getRec.Body.Bytes(), &body))
	require.Equal(t, "shadow", body.Memory.Mode)
	require.True(t, body.Memory.Tools.Enabled)
	require.Equal(t, "user-provider", body.Memory.Generation.Provider)
	require.Equal(t, "user-model", body.Memory.Generation.Model)
	require.Equal(t, userRuntimePath, filepath.Clean(body.MemoryConfigPath))

	postRec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/web/api/config/memory",
		strings.NewReader(`{"mode":"on"}`))
	req.Header.Set("Content-Type", "application/json")
	HandleChatWebAPIConfigMemory(postRec, req)
	require.Equal(t, http.StatusOK, postRec.Code, postRec.Body.String())

	saved, err := os.ReadFile(userRuntimePath)
	require.NoError(t, err)
	require.Contains(t, string(saved), "# user layer")
	require.Contains(t, string(saved), "mode: on")
	require.Contains(t, string(saved), "provider: user-provider")
	require.Contains(t, string(saved), "reasoningEffort: medium")
	overlay, err := memoryconfig.ReadOverlayFile(userRuntimePath)
	require.NoError(t, err)
	require.NotNil(t, overlay.Tools)
	require.NotNil(t, overlay.Tools.Enabled)
	require.True(t, *overlay.Tools.Enabled, "omitted tools stays unchanged in user layer")
}

// TestHandleChatWebAPIConfigMemoryProjectLayerOverridesUserMode 验证项目层
// 继承用户层的 mode，同时只覆盖自己写出的 provider；保存目标切到项目层。
func TestHandleChatWebAPIConfigMemoryProjectLayerOverridesUserMode(t *testing.T) {
	resetChatRuntimeConfigCacheForTest()
	t.Cleanup(resetChatRuntimeConfigCacheForTest)

	home := isolateWebHome(t)
	workspace := t.TempDir()
	t.Chdir(workspace)
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".aicli"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(home, ".aicli", "runtime.yaml"), []byte(`
memory:
  mode: shadow
  tools:
    enabled: true
  generation:
    provider: user-provider
    model: user-model
`), 0o644))
	projectRuntimePath := filepath.Join(workspace, ".aicli", "runtime.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(projectRuntimePath), 0o755))
	require.NoError(t, os.WriteFile(projectRuntimePath, []byte(`
memory:
  generation:
    provider: project-provider
`), 0o644))

	session := newWebTestSession()
	session.WorkspaceAnchor = workspace
	session.Config = &agentconfig.Config{}
	withWebTestSession(t, session)

	getRec := httptest.NewRecorder()
	HandleChatWebAPIConfigMemory(getRec, httptest.NewRequest(http.MethodGet, "/web/api/config/memory", nil))
	require.Equal(t, http.StatusOK, getRec.Code, getRec.Body.String())
	var body struct {
		Memory struct {
			Mode  string `json:"mode"`
			Tools struct {
				Enabled bool `json:"enabled"`
			} `json:"tools"`
			Generation struct {
				Provider string `json:"provider"`
				Model    string `json:"model"`
			} `json:"generation"`
		} `json:"memory"`
		MemoryConfigPath string `json:"memory_config_path"`
	}
	require.NoError(t, json.Unmarshal(getRec.Body.Bytes(), &body))
	require.Equal(t, "shadow", body.Memory.Mode)
	require.True(t, body.Memory.Tools.Enabled, "project layer inherits user tools.enabled")
	require.Equal(t, "project-provider", body.Memory.Generation.Provider)
	require.Equal(t, "user-model", body.Memory.Generation.Model, "project layer only overrides keys it writes")
	require.Equal(t, projectRuntimePath, filepath.Clean(body.MemoryConfigPath))

	postRec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/web/api/config/memory",
		strings.NewReader(`{"mode":"on"}`))
	req.Header.Set("Content-Type", "application/json")
	HandleChatWebAPIConfigMemory(postRec, req)
	require.Equal(t, http.StatusOK, postRec.Code, postRec.Body.String())

	projectSaved, err := os.ReadFile(projectRuntimePath)
	require.NoError(t, err)
	require.Contains(t, string(projectSaved), "mode: on")
	require.Contains(t, string(projectSaved), "provider: project-provider")
	userSaved, err := os.ReadFile(filepath.Join(home, ".aicli", "runtime.yaml"))
	require.NoError(t, err)
	require.Contains(t, string(userSaved), "mode: shadow", "user layer must remain untouched")
}

// TestChatWebPage_MemoryModeConfigControl 锁定配置页签确实渲染了 memory.mode
// 控件，并把 mode 一并提交到保存端点。
func TestChatWebPage_MemoryModeConfigControl(t *testing.T) {
	rec := httptest.NewRecorder()
	HandleChatWebPage(rec, httptest.NewRequest(http.MethodGet, ChatWebPath+"index.html", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	require.Contains(t, body, `id="config-memory-mode"`)
	require.Contains(t, body, "memory.mode")
	require.Contains(t, body, `id="config-memory-tools-enabled"`)
	require.Contains(t, body, "memory.tools.enabled")

	rec = httptest.NewRecorder()
	HandleChatWebPage(rec, httptest.NewRequest(http.MethodGet, ChatWebPath+"js/config-admin.js", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	admin := rec.Body.String()
	require.Contains(t, admin, "config-memory-mode")
	require.Contains(t, admin, "config-memory-tools-enabled")
	require.Contains(t, admin, "payload.tools")
	require.Contains(t, admin, "payload.mode")
	require.Contains(t, admin, "invalidateMemory()")
}

// TestHandleChatWebAPIConfigSnapshotIncludesMemoryMode 锁定配置页签使用的
// /web/api/config 快照也带 memory.mode（不只是 /web/api/config/memory）。
func TestHandleChatWebAPIConfigSnapshotIncludesMemoryMode(t *testing.T) {
	isolateWebPresetEnv(t)
	resetChatRuntimeConfigCacheForTest()
	t.Cleanup(resetChatRuntimeConfigCacheForTest)

	workspace := t.TempDir()
	t.Chdir(workspace)
	require.NoError(t, os.MkdirAll(filepath.Join(workspace, ".aicli"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(workspace, ".aicli", "runtime.yaml"), []byte(`
memory:
  mode: on
  tools:
    enabled: true
  generation:
    provider: snapshot-provider
`), 0o644))

	session := newWebTestSession()
	session.WorkspaceAnchor = workspace
	session.Config = &agentconfig.Config{}
	withWebTestSession(t, session)

	rec := httptest.NewRecorder()
	HandleChatWebAPIConfig(rec, httptest.NewRequest(http.MethodGet, "/web/api/config", nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var snap chatWebConfigSnapshot
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &snap))
	require.Equal(t, "on", snap.Memory.Mode)
	require.True(t, snap.Memory.Tools.Enabled)
	require.Equal(t, "snapshot-provider", snap.Memory.Generation.Provider)
}
