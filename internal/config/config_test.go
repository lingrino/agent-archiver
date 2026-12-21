package config

import (
	"strings"
	"testing"
)

func TestOpenAIConfig(t *testing.T) {
	for _, name := range []string{
		"AA_CLOUDFLARE_API_TOKEN", "AA_CLOUDFLARE_ACCOUNT_ID", "AA_FIRECRAWL_API_KEY",
		"AA_REDUCTO_API_KEY", "AA_EXA_API_KEY", "AA_X_BEARER_TOKEN", "AA_ELEVENLABS_API_KEY",
	} {
		t.Setenv(name, "fixture")
	}
	t.Setenv("AA_OPENAI_API_KEY", "")
	t.Setenv("AA_MODEL", "")
	t.Setenv("AA_CLEANUP_MODEL", "")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "AA_OPENAI_API_KEY") {
		t.Fatalf("missing key must fail configuration, got %v", err)
	}

	t.Setenv("AA_OPENAI_API_KEY", "test-key")
	cfg, err := Load()
	if err != nil || cfg.OpenAIAPIKey != "test-key" || cfg.Model != "gpt-6.3-astra" || cfg.CleanupModel != "gpt-6.3-astra" {
		t.Fatalf("unexpected default configuration, err = %v", err)
	}

	t.Setenv("AA_MODEL", "model-one")
	t.Setenv("AA_CLEANUP_MODEL", "model-two")
	cfg, err = Load()
	if err != nil || cfg.Model != "model-one" || cfg.CleanupModel != "model-two" {
		t.Fatalf("unexpected model overrides, err = %v", err)
	}
}
