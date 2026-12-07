package main

import (
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/internal/remotetools"
)

func TestGenerateHTTPTokenIsEphemeral(t *testing.T) {
	cfg := remotetools.DefaultConfig()
	token, err := generateHTTPToken(cfg)
	if err != nil {
		t.Fatalf("generateHTTPToken: %v", err)
	}
	if len(token) != 64 {
		t.Fatalf("token length = %d, want 64 hexadecimal characters", len(token))
	}
	if cfg.HTTP.TokenValue != token {
		t.Fatal("generated token was not installed as the in-memory HTTP credential")
	}
	if cfg.HTTP.TokenFile != "" {
		t.Fatalf("generated token unexpectedly uses token file %q", cfg.HTTP.TokenFile)
	}
}
