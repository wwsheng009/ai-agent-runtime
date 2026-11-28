package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestLoadConfigRecordsConfigSource pins the diagnostic field used by the HTTP
// banner: operators need to know which YAML file supplied the effective
// workspace/allowed roots, especially when a user-level config turns gateway
// mounts on.
func TestLoadConfigRecordsConfigSource(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "remote.yaml")
	body := "workspace: " + filepath.ToSlash(dir) + "\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := loadConfig(&serveFlags{configPath: path})
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.ConfigSource != path {
		t.Fatalf("ConfigSource = %q, want %q", cfg.ConfigSource, path)
	}
}
