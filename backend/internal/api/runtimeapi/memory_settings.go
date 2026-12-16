package runtimeapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"sort"
	"strings"

	agentconfig "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/errors"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/memoryconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/workspaceregistry"
)

// memory 段的服务端路由设置面（Memory v2 / Dreaming provider）：
//
//	GET /api/runtime/config/memory
//	PUT /api/runtime/config/memory
//
// 只读写 runtime.yaml 的 memory.mode、memory.tools.enabled 与
// memory.generation / consolidation / dreaming 的
// provider/model/reasoningEffort；其它 memory 字段保持不变。

type memorySettingsScope struct {
	WorkspacePath string
	DirectoryID   string
	Scope         string
}

type memorySettingsUpdateRequest struct {
	memoryconfig.Patch
	WorkspacePath *string `json:"workspace_path,omitempty"`
	DirectoryID   *string `json:"directory_id,omitempty"`
	Scope         *string `json:"scope,omitempty"`
}

type memorySettingsResponse struct {
	WorkspacePath    string                        `json:"workspace_path,omitempty"`
	ConfigPath       string                        `json:"config_path,omitempty"`
	Scope            string                        `json:"scope"`
	Settings         memoryconfig.Settings         `json:"settings"`
	Providers        []memoryconfig.ProviderOption `json:"providers"`
	ReasoningEfforts []string                      `json:"reasoning_efforts"`
	Updated          bool                          `json:"updated,omitempty"`
	Changed          bool                          `json:"changed,omitempty"`
	RestartRequired  bool                          `json:"restart_required,omitempty"`
	Warnings         []string                      `json:"warnings,omitempty"`
}

var memorySettingsReasoningEfforts = []string{"low", "medium", "high", "max"}

func (h *Handler) resolveMemorySettingsScope(workspacePath, directoryID, scope string) (memorySettingsScope, error) {
	workspacePath = strings.TrimSpace(workspacePath)
	directoryID = strings.TrimSpace(directoryID)
	scope = strings.ToLower(strings.TrimSpace(scope))
	if directoryID != "" {
		record, ok := h.workspaceDirectoryRegistry().Get(directoryID)
		if !ok {
			return memorySettingsScope{}, fmt.Errorf("%w: unknown directory id %s", workspaceregistry.ErrNotFound, directoryID)
		}
		workspacePath = record.Path
	}
	if workspacePath != "" {
		normalized, err := workspaceregistry.NormalizePath(workspacePath)
		if err != nil {
			return memorySettingsScope{}, err
		}
		workspacePath = normalized
	}
	if scope == "" {
		if workspacePath != "" {
			scope = "workspace"
		} else {
			scope = "user"
		}
	}
	switch scope {
	case "workspace":
		if workspacePath == "" {
			return memorySettingsScope{}, fmt.Errorf("workspace_path or directory_id is required for workspace-scoped memory settings")
		}
	case "user", "global", "server":
		scope = "user"
		workspacePath = ""
	default:
		return memorySettingsScope{}, fmt.Errorf("invalid memory settings scope %q (want workspace or user)", scope)
	}
	return memorySettingsScope{WorkspacePath: workspacePath, DirectoryID: directoryID, Scope: scope}, nil
}

func (h *Handler) memorySettingsTarget(scope memorySettingsScope) string {
	if scope.Scope == "workspace" && strings.TrimSpace(scope.WorkspacePath) != "" {
		return filepath.Join(scope.WorkspacePath, ".aicli", "runtime.yaml")
	}
	if h != nil && strings.TrimSpace(h.runtimeConfigFile) != "" {
		return strings.TrimSpace(h.runtimeConfigFile)
	}
	target, _ := agentconfig.RuntimeConfigWriteTarget()
	return strings.TrimSpace(target)
}

func (h *Handler) memorySettingsBase() memoryconfig.Settings {
	if h == nil || h.runtimeConfig == nil {
		return memoryconfig.SettingsFromRuntime(nil)
	}
	return memoryconfig.SettingsFromRuntime(h.runtimeConfig)
}

func (h *Handler) memorySettingsSnapshot(scope memorySettingsScope) (memoryconfig.Settings, string, error) {
	settings := h.memorySettingsBase()
	target := h.memorySettingsTarget(scope)
	if scope.Scope == "workspace" && strings.TrimSpace(scope.WorkspacePath) != "" {
		overlay, err := memoryconfig.ReadOverlayFile(target)
		if err != nil {
			return settings, target, err
		}
		settings = memoryconfig.ApplyOverlay(settings, overlay)
	}
	return settings, target, nil
}

func (h *Handler) memorySettingsResponse(scope memorySettingsScope, settings memoryconfig.Settings, target string, updated, changed bool) memorySettingsResponse {
	resp := memorySettingsResponse{
		WorkspacePath:    scope.WorkspacePath,
		ConfigPath:       target,
		Scope:            scope.Scope,
		Settings:         settings,
		Providers:        h.memoryProviderOptions(),
		ReasoningEfforts: append([]string(nil), memorySettingsReasoningEfforts...),
		Updated:          updated,
		Changed:          changed,
	}
	if updated && changed {
		active := false
		if scope.Scope == "workspace" {
			active = h.MemoryRuntimeForWorkspace(scope.WorkspacePath) != nil
		} else {
			active = len(h.memoryRuntimeSnapshot()) > 0
		}
		if active {
			resp.RestartRequired = true
			resp.Warnings = append(resp.Warnings,
				"已保存到 runtime.yaml；已启动的 memory runtime 会在服务重启或重新初始化后使用新的 memory 配置。")
		}
	}
	return resp
}

func (h *Handler) memoryProviderOptions() []memoryconfig.ProviderOption {
	if h == nil {
		return []memoryconfig.ProviderOption{}
	}
	if h.llmRuntime != nil {
		return runtimeMemoryProviderOptions(h.llmRuntime)
	}
	return memoryconfig.ProviderOptions(h.aicliConfigSnapshot())
}

func runtimeMemoryProviderOptions(runtime *llm.LLMRuntime) []memoryconfig.ProviderOption {
	if runtime == nil {
		return []memoryconfig.ProviderOption{}
	}
	defaultProvider := defaultAgentProvider(runtime)
	defaultModel := defaultAgentModel(runtime)
	names := runtime.ListProviders()
	sort.Strings(names)
	out := make([]memoryconfig.ProviderOption, 0, len(names))
	for _, name := range names {
		models := runtimeProviderModels(runtime, name, defaultProvider, defaultModel)
		providerDefault := runtimeProviderDefaultModel(runtime, name, defaultProvider, defaultModel, models)
		out = append(out, memoryconfig.ProviderOption{
			Name:         name,
			Enabled:      true,
			DefaultModel: providerDefault,
			Models:       models,
		})
	}
	return out
}

// GetMemorySettings returns effective memory provider routes and configured
// provider/model options for the runtime settings UI.
func (h *Handler) GetMemorySettings(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	scope, err := h.resolveMemorySettingsScope(
		query.Get("workspace_path"),
		query.Get("directory_id"),
		query.Get("scope"),
	)
	if err != nil {
		h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, err.Error()))
		return
	}
	settings, target, err := h.memorySettingsSnapshot(scope)
	if err != nil {
		h.writeError(w, http.StatusInternalServerError,
			errors.Wrap(errors.ErrConfigInvalid, "failed to load memory settings", err))
		return
	}
	h.writeJSON(w, http.StatusOK, h.memorySettingsResponse(scope, settings, target, false, false))
}

// UpdateMemorySettings saves a partial update of memory mode, tools.enabled,
// and the memory provider routes.
func (h *Handler) UpdateMemorySettings(w http.ResponseWriter, r *http.Request) {
	req := &memorySettingsUpdateRequest{}
	if err := json.NewDecoder(r.Body).Decode(req); err != nil {
		h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed,
			"failed to parse request body"))
		return
	}
	query := r.URL.Query()
	workspacePath := query.Get("workspace_path")
	directoryID := query.Get("directory_id")
	scopeValue := query.Get("scope")
	if req.WorkspacePath != nil {
		workspacePath = *req.WorkspacePath
	}
	if req.DirectoryID != nil {
		directoryID = *req.DirectoryID
	}
	if req.Scope != nil {
		scopeValue = *req.Scope
	}
	scope, err := h.resolveMemorySettingsScope(workspacePath, directoryID, scopeValue)
	if err != nil {
		h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, err.Error()))
		return
	}
	normalized, err := memoryconfig.NormalizePatch(req.Patch)
	if err != nil {
		h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, err.Error()))
		return
	}
	target := h.memorySettingsTarget(scope)
	if strings.TrimSpace(target) == "" {
		h.writeError(w, http.StatusBadRequest,
			errors.New(errors.ErrValidationFailed, "no writable runtime config for memory settings"))
		return
	}
	changed, err := memoryconfig.WritePatchFile(target, normalized)
	if err != nil {
		h.writeError(w, http.StatusInternalServerError,
			errors.Wrap(errors.ErrConfigInvalid, "failed to save memory settings", err))
		return
	}
	if scope.Scope == "user" && h.runtimeConfig != nil {
		current := h.memorySettingsBase()
		updated, applyErr := memoryconfig.ApplyPatch(current, normalized)
		if applyErr == nil {
			memoryconfig.ApplySettings(&h.runtimeConfig.Memory, updated)
		}
	}
	settings, _, err := h.memorySettingsSnapshot(scope)
	if err != nil {
		settings = h.memorySettingsBase()
	}
	h.writeJSON(w, http.StatusOK, h.memorySettingsResponse(scope, settings, target, true, changed))
}
