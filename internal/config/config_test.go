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

func TestOpenAIKeyIsOptional(t *testing.T) {
	cfg, err := LoadFrom(envMap(validEnv()))
	if err != nil {
		t.Fatalf("the app must start without OpenAI credentials: %v", err)
	}
	if cfg.OpenAI.Enabled() {
		t.Error("OpenAI should be disabled without a key")
	}
}

func TestOpenAIDefaults(t *testing.T) {
	cfg, err := LoadFrom(envMap(validEnv()))
	if err != nil {
		t.Fatal(err)
	}
	o := cfg.OpenAI
	if o.BaseURL != "https://api.openai.com/v1" || o.EmbeddingModel != "text-embedding-3-small" ||
		o.EmbeddingDimensions != 1536 || o.Timeout != 60*time.Second || o.MaxRetries != 3 {
		t.Errorf("openai defaults: %+v", o)
	}
	e := cfg.Embedding
	if e.Workers != 1 || e.BatchSize != 100 || e.PollInterval != 10*time.Second || e.MaxAttempts != 5 {
		t.Errorf("embedding defaults: %+v", e)
	}
}

func TestOpenAIEnabledRequiresChatModel(t *testing.T) {
	env := validEnv()
	env["OPENAI_API_KEY"] = "test-key"
	_, err := LoadFrom(envMap(env))
	if err == nil || !strings.Contains(err.Error(), "OPENAI_CHAT_MODEL") {
		t.Fatalf("expected chat model error, got %v", err)
	}
	env["OPENAI_CHAT_MODEL"] = "chat-model"
	env["OPENAI_BASE_URL"] = "http://localhost:9999/v1/"
	cfg, err := LoadFrom(envMap(env))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.OpenAI.Enabled() || cfg.OpenAI.BaseURL != "http://localhost:9999/v1" {
		t.Errorf("openai config: enabled=%v base=%q", cfg.OpenAI.Enabled(), cfg.OpenAI.BaseURL)
	}
}

func TestOpenAIRejectsPlainHTTPToRemoteHost(t *testing.T) {
	for _, base := range []string{"http://api.example.com/v1", "ftp://x", "not a url", "https://u:p@api.example.com/v1"} {
		env := validEnv()
		env["OPENAI_BASE_URL"] = base
		if _, err := LoadFrom(envMap(env)); err == nil || !strings.Contains(err.Error(), "OPENAI_BASE_URL") {
			t.Errorf("%q: expected OPENAI_BASE_URL error, got %v", base, err)
		}
	}
}

func TestLoadInvalidAIValues(t *testing.T) {
	env := validEnv()
	env["OPENAI_EMBEDDING_DIMENSIONS"] = "4096"
	env["OPENAI_TIMEOUT"] = "10ms"
	env["OPENAI_MAX_RETRIES"] = "-1"
	env["EMBEDDING_WORKERS"] = "0"
	env["EMBEDDING_BATCH_SIZE"] = "5000"
	env["EMBEDDING_POLL_INTERVAL"] = "1ms"
	env["EMBEDDING_MAX_ATTEMPTS"] = "0"
	env["CHUNK_SIZE"] = "9000"
	_, err := LoadFrom(envMap(env))
	if err == nil {
		t.Fatal("expected error")
	}
	for _, want := range []string{"OPENAI_EMBEDDING_DIMENSIONS", "OPENAI_TIMEOUT", "OPENAI_MAX_RETRIES",
		"EMBEDDING_WORKERS", "EMBEDDING_BATCH_SIZE", "EMBEDDING_POLL_INTERVAL", "EMBEDDING_MAX_ATTEMPTS", "CHUNK_SIZE"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %s: %v", want, err)
		}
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
