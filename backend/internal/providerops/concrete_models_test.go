package providerops

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/modelcard"
)

func TestFetchModelsOnlyConcreteIDs(t *testing.T) {
	for _, tc := range []struct{ protocol, payload string }{
		{"openai", `{"data":[" * ",{"id":"family-*"},{"id":"real"}]}`},
		{"gemini", `{"models":[{"name":"models/*"},{"name":"models/real"}]}`},
		{"openai", `{"response":{"data":[{"id":"family-*","architecture":{}},{"id":"real"}]}}`},
		{"openai", `["*", "family-*"]`},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, tc.payload)
			}))
			defer s.Close()
			result, err := FetchModels(t.Context(), FetchModelsRequest{
				Provider:      config.Provider{BaseURL: s.URL, AuthMode: "oauth"},
				LoginProtocol: tc.protocol, ModelsPath: "/models",
			})
			if tc.payload[0] == '[' {
				require.ErrorContains(t, err, "empty model list")
				return
			}
			require.NoError(t, err)
			require.Equal(t, s.URL+"/models", result.Endpoint)
			require.Len(t, result.Models, 1)
			require.Equal(t, "real", result.Models[0].ID)
		})
	}
}

func TestProbeModelsExcludePatternsBeforeBudgetAndDispatch(t *testing.T) {
	var sent atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent.Add(1)
		var body struct{ Model string }
		if json.NewDecoder(r.Body).Decode(&body) != nil || body.Model != "real" {
			t.Errorf("unexpected probe: %+v", body)
		}
		_, _ = io.WriteString(w, probeContextSuccessResponse)
	}))
	defer server.Close()
	provider := config.Provider{Protocol: "openai", BaseURL: server.URL}
	models := []ModelInfo{{ID: "*"}, {ID: "family-*"}, {ID: " real "}}
	protocols := []string{"openai"}
	expect := []string{"real"}
	assertProbeContextMatrixShape(t, ProbeMatrix(ProbeMatrixRequest{
		Provider: provider, Models: []string{"*", "family-*", " real "}, Protocols: protocols,
	}), expect, protocols)
	targets := []ModelProbeTarget{}
	for _, m := range models {
		targets = append(targets, ModelProbeTarget{Model: m.ID, Protocols: protocols})
	}
	assertProbeContextMatrixShape(t, ProbeTargetsMatrix(ProbeTargetsRequest{
		Provider: provider, Targets: targets,
	}), expect, protocols)
	result := ProbeModelsForClassification(ClassificationProbeRequest{
		Catalog: &modelcard.Catalog{}, Provider: provider, Models: models,
		Protocols: protocols, DefaultModel: "*", MaxModels: 1,
	})
	require.Equal(t, expect, result.ProbedModelIDs)
	require.Empty(t, result.UnprobedModelIDs)
	assertProbeContextMatrixShape(t, result.Matrix, expect, protocols)
	require.EqualValues(t, 3, sent.Load())
}
