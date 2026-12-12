package config

import (
	"strings"
	"testing"
	"time"
)

func envMap(m map[string]string) LookupFunc {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

func validEnv() map[string]string {
	return map[string]string{
		"DATABASE_URL":   "postgres://u:p@localhost:5432/studymate?sslmode=disable",
		"SESSION_SECRET": strings.Repeat("s", 32),
	}
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := LoadFrom(envMap(validEnv()))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.App.Env != EnvDevelopment || cfg.App.Port != 8080 || cfg.App.IsProduction() {
		t.Errorf("app defaults: %+v", cfg.App)
	}
	if cfg.Session.Duration != 7*24*time.Hour || cfg.Session.CookieName != "studymate_session" {
		t.Errorf("session defaults: %+v", cfg.Session)
	}
	if cfg.Storage.DocumentPath != "./data/documents" || cfg.Storage.MaxUploadBytes != 25<<20 {
		t.Errorf("storage defaults: %+v", cfg.Storage)
	}
	if cfg.Processing.ChunkSize != 1000 || cfg.Processing.ChunkOverlap != 150 || cfg.Retrieval.TopK != 5 {
		t.Errorf("processing/retrieval defaults: %+v %+v", cfg.Processing, cfg.Retrieval)
	}
	p := cfg.Processing
	if p.Workers != 2 || p.PollInterval != 10*time.Second || p.Timeout != 2*time.Minute ||
		p.MaxAttempts != 3 || p.MaxPages != 2000 || p.MaxChars != 5_000_000 {
		t.Errorf("processing worker defaults: %+v", p)
	}
}

func TestLoadInvalidProcessingValues(t *testing.T) {
	env := validEnv()
	env["PROCESSING_WORKERS"] = "0"
	env["PROCESSING_POLL_INTERVAL"] = "10ms"
	env["PROCESSING_TIMEOUT"] = "1s"
	env["PROCESSING_MAX_ATTEMPTS"] = "50"
	env["PROCESSING_MAX_PAGES"] = "-1"
	env["PROCESSING_MAX_CHARS"] = "10"

	_, err := LoadFrom(envMap(env))
	if err == nil {
		t.Fatal("expected error")
	}
	for _, want := range []string{"PROCESSING_WORKERS", "PROCESSING_POLL_INTERVAL", "PROCESSING_TIMEOUT",
		"PROCESSING_MAX_ATTEMPTS", "PROCESSING_MAX_PAGES", "PROCESSING_MAX_CHARS"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %s: %v", want, err)
		}
	}
}

func TestOpenAIKeyNotRequiredYet(t *testing.T) {
	if _, err := LoadFrom(envMap(validEnv())); err != nil {
		t.Fatalf("Phase 1 must start without OpenAI credentials: %v", err)
	}
}

func TestLoadMissingRequired(t *testing.T) {
	_, err := LoadFrom(envMap(map[string]string{}))
	if err == nil {
		t.Fatal("expected error")
	}
	for _, key := range []string{"DATABASE_URL", "SESSION_SECRET"} {
		if !strings.Contains(err.Error(), key) {
			t.Errorf("error does not mention %s: %v", key, err)
		}
	}
}

func TestLoadInvalidValues(t *testing.T) {
	env := validEnv()
	env["SESSION_SECRET"] = "short"
	env["APP_PORT"] = "abc"
	env["SESSION_DURATION"] = "forever"
	env["APP_ENV"] = "staging"
	env["DATABASE_URL"] = "mysql://x"
	env["CHUNK_OVERLAP"] = "2000"
	env["MAX_UPLOAD_SIZE_MB"] = "0"

	_, err := LoadFrom(envMap(env))
	if err == nil {
		t.Fatal("expected error")
	}
	for _, want := range []string{"SESSION_SECRET", "APP_PORT", "SESSION_DURATION", "APP_ENV", "DATABASE_URL", "CHUNK_OVERLAP", "MAX_UPLOAD_SIZE_MB"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %s: %v", want, err)
		}
	}
}

func TestRejectsExampleSecret(t *testing.T) {
	env := validEnv()
	env["SESSION_SECRET"] = placeholderSecret
	if _, err := LoadFrom(envMap(env)); err == nil || !strings.Contains(err.Error(), "example value") {
		t.Errorf("expected placeholder secret to be rejected, got %v", err)
	}
}

func TestParseEnvLine(t *testing.T) {
	cases := []struct {
		in        string
		key, val  string
		ok, isErr bool
	}{
		{"# comment", "", "", false, false},
		{"", "", "", false, false},
		{"A=1", "A", "1", true, false},
		{"export B = two ", "B", "two", true, false},
		{`C="quoted value"`, "C", "quoted value", true, false},
		{"D=", "D", "", true, false},
		{"novalue", "", "", false, true},
	}
	for _, c := range cases {
		k, v, ok, err := parseEnvLine(c.in)
		if (err != nil) != c.isErr || ok != c.ok || k != c.key || v != c.val {
			t.Errorf("parseEnvLine(%q) = %q,%q,%v,%v", c.in, k, v, ok, err)
		}
	}
}
