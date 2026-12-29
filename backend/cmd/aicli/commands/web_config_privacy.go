package commands

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/privacy"
)

const ChatWebAPIConfigPrivacyPath = "/web/api/config/privacy"

func HandleChatWebAPIConfigPrivacy(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		chatWebWriteError(w, http.StatusMethodNotAllowed, errors.New("method not allowed"))
		return
	}
	path, err := chatWebConfigPath()
	session := chatWebSession()
	if err != nil || path == "" || session == nil || session.Config == nil {
		chatWebWriteError(w, http.StatusBadRequest, errNoConfigPath())
		return
	}
	if r.Method == http.MethodPost {
		var next *privacy.Config
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		dec.DisallowUnknownFields()
		if dec.Decode(&next) != nil || next == nil || dec.Decode(new(any)) != io.EOF {
			chatWebWriteError(w, http.StatusBadRequest, errors.New("invalid privacy configuration"))
			return
		}
		if err := next.Validate(); err != nil {
			chatWebWriteError(w, http.StatusBadRequest, err)
			return
		}
		if err := agentconfig.UpdateGlobalPrivacy(path, *next); err != nil {
			chatWebWriteError(w, http.StatusInternalServerError, err)
			return
		}
		chatWebRefreshSessionConfig()
		// The global switch and rules are the default for every provider, so
		// rebuild the active provider and drop cached routes after either
		// changing.
		for name := range session.Config.Providers.Items {
			chatWebInvalidateRuntimeProvider(name)
		}
	}
	writeWebAPIJSON(w, http.StatusOK, map[string]any{
		"status": "ok", "privacy": privacy.Global(session.Config.Providers.Privacy), "defaults": privacy.Defaults(),
	})
}
