package main

import (
	"strings"
	"testing"
)

// serve --watch (contract 0149): dev mode only. Deploy target dev (the default) takes it; any other target,
// --request-only and RANGKA_ENV=production refuse it; without the flag Config.Watch stays false.
func TestServeWatchFlag(t *testing.T) {
	t.Setenv("RANGKA_ENV", "")
	t.Setenv("RANGKA_DEPLOY_TARGET", "")
	t.Setenv("RANGKA_REQUEST_ONLY", "")
	base := []string{"--apps", "a", "--db", "postgres://unused"}
	if cfg, err := serveConfig(base); err != nil || cfg.Watch {
		t.Fatalf("no flag: %v %v", cfg.Watch, err)
	}
	if cfg, err := serveConfig(append(base, "--watch")); err != nil || !cfg.Watch {
		t.Fatalf("dev: %v %v", cfg.Watch, err)
	}
	for _, extra := range [][]string{{"--deploy-target", "docker"}, {"--deploy-target", "desktop"}, {"--deploy-target", "cloud"}, {"--request-only"}} {
		if _, err := serveConfig(append(append(base, "--watch"), extra...)); err == nil || !strings.Contains(err.Error(), "--watch") {
			t.Errorf("--watch %v accepted: %v", extra, err)
		}
	}
	t.Setenv("RANGKA_ENV", "production")
	if _, err := serveConfig(append(base, "--watch")); err == nil {
		t.Error("--watch with RANGKA_ENV=production accepted")
	}
}
