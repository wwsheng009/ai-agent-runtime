package providerops

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/modelcard"
)

func TestProbeModelsForClassificationUsesActualRequestsAsPrimary(t *testing.T) {
	var mu sync.Mutex
	requests := make(map[string]int)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]interface{}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode probe body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		modelID, _ := body["model"].(string)
		key := r.URL.Path + "|" + modelID
		mu.Lock()
		requests[key]++
		mu.Unlock()
		if strings.Contains(modelID, "image") {
			t.Errorf("image model must not be probed: %s %s", r.URL.Path, modelID)
		}
		switch r.URL.Path {
		case "/v1/chat/completions":
			if modelID == "gpthelp/gpt-6-astra" || modelID == "gpthelp/gpt-6.1-sol" {
				_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","choices":[{"message":{"content":"hi"}}]}`))
				return
			}
		case "/v1/responses":
			if modelID == "gpthelp/gpt-6.1-sol" || modelID == "gpthelp/gpt-6.2-astra" {
				_, _ = w.Write([]byte(`{"object":"response","id":"resp_1","status":"completed","output":[]}`))
				return
			}
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"model is not supported for this format"}}`))
	}))
	defer server.Close()

	catalog, _, err := modelcard.LoadSources([]modelcard.Source{modelcard.BuiltinSource()}, true)
	if err != nil {
		t.Fatalf("load builtin catalog: %v", err)
	}
	models := []ModelInfo{
		{ID: "gpthelp/gpt-6-astra"},
		{ID: "gpthelp/gpt-6.1-sol"},
		{ID: "gpthelp/gpt-6.2-astra"},
		{ID: "gpthelp/gpt-image-2"},
	}
	result := ProbeModelsForClassification(ClassificationProbeRequest{
		Context:              context.Background(),
		Config:               providerOpsTestConfig(t),
		ProviderName:         "magpie",
		Provider:             config.Provider{Protocol: "openai", BaseURL: server.URL, APIKey: "sk-test"},
		CurrentLoginProtocol: "openai",
		Models:               models,
		Catalog:              catalog,
		DefaultModel:         "gpthelp/gpt-6.1-sol",
		MaxModels:            8,
		Budget:               5 * time.Second,
		RequestTimeout:       2 * time.Second,
		MaxConcurrency:       4,
	})

	evidence := result.Evidence
	if got := evidence["gpthelp/gpt-6-astra"]; !got.Supports("openai") || got.Supports("codex") || got.Supports("anthropic") {
		t.Fatalf("gpt-6-astra evidence = %+v, want only openai (card codex hint must not override probe)", got)
	}
	if got := evidence["gpthelp/gpt-6.1-sol"]; !got.Supports("openai") || !got.Supports("codex") || got.Supports("anthropic") {
		t.Fatalf("gpt-6.1-sol evidence = %+v, want openai+codex", got)
	}
	if got := evidence["gpthelp/gpt-6.2-astra"]; got.Supports("openai") || !got.Supports("codex") || got.Supports("anthropic") {
		t.Fatalf("gpt-6.2-astra evidence = %+v, want only codex", got)
	}
	if _, ok := evidence["gpthelp/gpt-image-2"]; ok {
		t.Fatalf("image model should not have probe evidence: %+v", evidence["gpthelp/gpt-image-2"])
	}

	mu.Lock()
	defer mu.Unlock()
	for _, modelID := range []string{"gpthelp/gpt-6-astra", "gpthelp/gpt-6.1-sol", "gpthelp/gpt-6.2-astra"} {
		for _, path := range []string{"/v1/chat/completions", "/v1/responses", "/v1/messages"} {
			if requests[path+"|"+modelID] != 1 {
				t.Errorf("expected exactly one probe for %s %s, got %d (all=%v)", path, modelID, requests[path+"|"+modelID], requests)
			}
		}
	}
	if len(requests) != 9 {
		t.Fatalf("probe request count = %d, want 9 (3 models x 3 protocols): %v", len(requests), requests)
	}
}

func TestProbeModelsForClassificationPrioritizesDefaultAndReportsBudget(t *testing.T) {
	var requested sync.Map
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		modelID, _ := body["model"].(string)
		requested.Store(modelID, true)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"model is not supported for this format"}}`))
	}))
	defer server.Close()

	catalog, _, err := modelcard.LoadSources([]modelcard.Source{modelcard.BuiltinSource()}, true)
	if err != nil {
		t.Fatalf("load builtin catalog: %v", err)
	}
	result := ProbeModelsForClassification(ClassificationProbeRequest{
		Context:              context.Background(),
		Config:               providerOpsTestConfig(t),
		ProviderName:         "gateway",
		Provider:             config.Provider{Protocol: "openai", BaseURL: server.URL, APIKey: "sk-test"},
		CurrentLoginProtocol: "openai",
		Models: []ModelInfo{
			{ID: "unclassified-a"},
			{ID: "preferred-model"},
			{ID: "unclassified-b"},
		},
		Catalog:        catalog,
		DefaultModel:   "preferred-model",
		MaxModels:      1,
		Budget:         2 * time.Second,
		RequestTimeout: time.Second,
		MaxConcurrency: 2,
	})
	if len(result.ProbedModelIDs) != 1 || result.ProbedModelIDs[0] != "preferred-model" {
		t.Fatalf("default model must be probed first within cap: %+v", result.ProbedModelIDs)
	}
	if _, ok := requested.Load("preferred-model"); !ok {
		t.Fatalf("preferred model was not probed")
	}
	if len(result.UnprobedModelIDs) != 2 {
		t.Fatalf("unprobed = %+v, want 2 models", result.UnprobedModelIDs)
	}
	if len(result.Warnings) == 0 || !strings.Contains(result.Warnings[0], "最多处理 1 个模型") {
		t.Fatalf("expected cap warning, got %+v", result.Warnings)
	}
	for _, unprobed := range result.UnprobedModelIDs {
		if _, ok := requested.Load(unprobed); ok {
			t.Fatalf("capped model %q should not be probed", unprobed)
		}
	}
}
