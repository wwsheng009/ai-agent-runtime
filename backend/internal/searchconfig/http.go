package searchconfig

import (
	"encoding/json"
	"io"
	"mime"
	"net/http"

	"github.com/wwsheng009/ai-agent-runtime/internal/config"
)

// Handler deliberately exposes no file path, arbitrary auth reference or
// environment-variable selector. Both hosts use the same user-scoped contract.
func Handler(writeMethod string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		fail := func(status int, message string) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": message, "message": message})
		}
		var view View
		switch r.Method {
		case http.MethodGet:
			c, err := Snapshot(config.WebSearchConfig{})
			if err != nil {
				fail(500, err.Error())
				return
			}
			view = describe(c)
		case writeMethod:
			media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if media != "application/json" {
				fail(415, "expected application/json")
				return
			}
			var p Update
			dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
			dec.DisallowUnknownFields()
			if dec.Decode(&p) != nil || dec.Decode(new(any)) != io.EOF {
				fail(400, "invalid search settings")
				return
			}
			updated, err := save(Path(), p)
			if err != nil {
				fail(400, err.Error())
				return
			}
			view = updated
		default:
			w.Header().Set("Allow", "GET, "+writeMethod)
			fail(405, "method not allowed")
			return
		}
		_ = json.NewEncoder(w).Encode(view)
	}
}
