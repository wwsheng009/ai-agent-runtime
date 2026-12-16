package commands

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/memoryconfig"
)

// chatWebMemoryWriteTarget resolves the runtime.yaml layer that a memory
// provider route write should update for the current micro-web session.
// Layered .aicli configs write the highest writable layer; an explicit
// single-file runtime config is updated in place.
func chatWebMemoryWriteTarget(session *ChatSession, runtimeConfig *runtimecfg.RuntimeConfig) (string, error) {
	if session == nil {
		return "", fmt.Errorf("no active session")
	}
	effectivePath := resolveRuntimeToolConfigPath(session.Config, session)
	if effectivePath != "" && !chatRuntimeConfigLayerMatch(effectivePath) {
		return effectivePath, nil
	}
	workspace := ""
	if runtimeConfig != nil {
		workspace = strings.TrimSpace(runtimeConfig.Workspace.Root)
	}
	if workspace == "" {
		workspace = strings.TrimSpace(resolveLocalWorkspacePath(runtimeConfig, session))
	}
	if workspace != "" {
		if target, _ := agentconfig.RuntimeConfigWriteTargetFrom(workspace); strings.TrimSpace(target) != "" {
			return target, nil
		}
	}
	if target, _ := agentconfig.RuntimeConfigWriteTarget(); strings.TrimSpace(target) != "" {
		return target, nil
	}
	return "", fmt.Errorf("no writable runtime config layer for memory provider settings")
}

func chatWebMemorySettings(session *ChatSession) (memoryconfig.Settings, string, error) {
	if session == nil {
		return memoryconfig.Settings{}, "", nil
	}
	runtimeConfig := loadRuntimeToolConfig(session.Config, session)
	settings := memoryconfig.SettingsFromRuntime(runtimeConfig)
	target, err := chatWebMemoryWriteTarget(session, runtimeConfig)
	if err != nil {
		return settings, "", err
	}
	return settings, target, nil
}

func chatWebMemoryRuntimeActive(session *ChatSession) bool {
	host := localChatRuntimeHostOf(session)
	return host != nil && host.MemoryRuntime != nil
}

// HandleChatWebAPIConfigMemory reads or saves the memory mode, tools switch,
// and automatic memory provider routes
// (memory.generation/consolidation/dreaming) in runtime.yaml. Layered .aicli
// files are merged on read; writes go to the highest writable layer.
//
//	GET  /web/api/config/memory
//	POST /web/api/config/memory
func HandleChatWebAPIConfigMemory(w http.ResponseWriter, r *http.Request) {
	session := chatWebSession()
	if session == nil {
		chatWebWriteError(w, http.StatusBadRequest, errors.New("no active session"))
		return
	}
	switch r.Method {
	case http.MethodGet:
		settings, target, err := chatWebMemorySettings(session)
		if err != nil {
			chatWebWriteError(w, http.StatusBadRequest, err)
			return
		}
		writeWebAPIJSON(w, http.StatusOK, map[string]interface{}{
			"status":             "ok",
			"memory":             settings,
			"memory_config_path": target,
			"providers":          memoryconfig.ProviderOptions(session.Config),
		})
	case http.MethodPost:
		var patch memoryconfig.Patch
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&patch); err != nil {
			chatWebWriteError(w, http.StatusBadRequest, err)
			return
		}
		normalized, err := memoryconfig.NormalizePatch(patch)
		if err != nil {
			chatWebWriteError(w, http.StatusBadRequest, err)
			return
		}
		runtimeConfig := loadRuntimeToolConfig(session.Config, session)
		target, err := chatWebMemoryWriteTarget(session, runtimeConfig)
		if err != nil {
			chatWebWriteError(w, http.StatusBadRequest, err)
			return
		}
		changed, err := memoryconfig.WritePatchFile(target, normalized)
		if err != nil {
			chatWebWriteError(w, http.StatusInternalServerError, err)
			return
		}
		invalidateChatRuntimeConfigCache()
		updatedConfig := loadRuntimeToolConfig(session.Config, session)
		settings := memoryconfig.SettingsFromRuntime(updatedConfig)
		writeWebAPIJSON(w, http.StatusOK, map[string]interface{}{
			"status":             "ok",
			"changed":            changed,
			"memory":             settings,
			"memory_config_path": target,
			"providers":          memoryconfig.ProviderOptions(session.Config),
			"restart_required":   chatWebMemoryRuntimeActive(session),
		})
	default:
		w.Header().Set("Allow", "GET, POST")
		chatWebWriteError(w, http.StatusMethodNotAllowed, errors.New("method not allowed"))
	}
}
