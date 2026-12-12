// Package config loads application configuration from environment variables.
package config

import (
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Environment names.
const (
	EnvDevelopment = "development"
	EnvProduction  = "production"
)

// Config holds all runtime configuration. It is built once at startup and
// passed explicitly to the components that need it.
type Config struct {
	App        AppConfig
	DB         DBConfig
	Session    SessionConfig
	OpenAI     OpenAIConfig
	Storage    StorageConfig
	Processing ProcessingConfig
	Retrieval  RetrievalConfig
	SMTP       SMTPConfig
}

type AppConfig struct {
	Env      string
	Port     int
	BaseURL  string
	LogLevel slog.Level
}

type DBConfig struct {
	URL          string
	MaxOpenConns int
	MaxIdleConns int
}

type SessionConfig struct {
	// Secret signs CSRF tokens. It must stay stable across restarts.
	Secret          string
	CookieName      string
	Duration        time.Duration
	CleanupInterval time.Duration
}

// OpenAIConfig is loaded now so configuration is documented in one place;
// it is validated when AI features are enabled in a later phase.
type OpenAIConfig struct {
	APIKey              string
	ChatModel           string
	EmbeddingModel      string
	EmbeddingDimensions int
}

type StorageConfig struct {
	DocumentPath   string
	MaxUploadBytes int64
}

// ProcessingConfig controls background text extraction and chunking.
type ProcessingConfig struct {
	// ChunkSize and ChunkOverlap are measured in characters (Unicode code
	// points), not tokens.
	ChunkSize    int
	ChunkOverlap int
	// Workers is the number of documents processed concurrently.
	Workers int
	// PollInterval is how often idle workers look for pending documents.
	// New uploads wake a worker immediately.
	PollInterval time.Duration
	// Timeout bounds the processing of a single document.
	Timeout time.Duration
	// MaxAttempts is how many times a document is tried after transient
	// errors (storage or database) before it is marked failed.
	MaxAttempts int
	// MaxPages caps the number of PDF pages extracted.
	MaxPages int
	// MaxChars caps the extracted text per document; longer text is
	// truncated.
	MaxChars int
}

type RetrievalConfig struct {
	TopK int
}

type SMTPConfig struct {
	Host     string
	Port     int
	Username string
	Password string
	From     string
}

// IsProduction reports whether the app runs in production mode.
func (c AppConfig) IsProduction() bool { return c.Env == EnvProduction }

// Addr returns the listen address for the HTTP server.
func (c AppConfig) Addr() string { return fmt.Sprintf(":%d", c.Port) }

// Load reads configuration from the process environment.
func Load() (*Config, error) {
	return LoadFrom(os.LookupEnv)
}

// LookupFunc matches os.LookupEnv so tests can supply their own environment.
type LookupFunc func(key string) (string, bool)

// LoadFrom reads configuration using the given lookup function. All problems
// are collected and returned together so a misconfigured deployment fails
// with one clear message.
func LoadFrom(lookup LookupFunc) (*Config, error) {
	r := reader{lookup: lookup}

	cfg := &Config{
		App: AppConfig{
			Env:      r.str("APP_ENV", EnvDevelopment),
			Port:     r.integer("APP_PORT", 8080),
			BaseURL:  r.str("APP_BASE_URL", "http://localhost:8080"),
			LogLevel: r.logLevel("LOG_LEVEL", slog.LevelInfo),
		},
		DB: DBConfig{
			URL:          r.required("DATABASE_URL"),
			MaxOpenConns: r.integer("DB_MAX_OPEN_CONNS", 25),
			MaxIdleConns: r.integer("DB_MAX_IDLE_CONNS", 5),
		},
		Session: SessionConfig{
			Secret:          r.required("SESSION_SECRET"),
			CookieName:      r.str("SESSION_COOKIE_NAME", "studymate_session"),
			Duration:        r.duration("SESSION_DURATION", 7*24*time.Hour),
			CleanupInterval: r.duration("SESSION_CLEANUP_INTERVAL", time.Hour),
		},
		OpenAI: OpenAIConfig{
			APIKey:              r.str("OPENAI_API_KEY", ""),
			ChatModel:           r.str("OPENAI_CHAT_MODEL", ""),
			EmbeddingModel:      r.str("OPENAI_EMBEDDING_MODEL", "text-embedding-3-small"),
			EmbeddingDimensions: r.integer("OPENAI_EMBEDDING_DIMENSIONS", 1536),
		},
		Storage: StorageConfig{
			DocumentPath:   r.str("DOCUMENT_STORAGE_PATH", "./data/documents"),
			MaxUploadBytes: int64(r.integer("MAX_UPLOAD_SIZE_MB", 25)) << 20,
		},
		Processing: ProcessingConfig{
			ChunkSize:    r.integer("CHUNK_SIZE", 1000),
			ChunkOverlap: r.integer("CHUNK_OVERLAP", 150),
			Workers:      r.integer("PROCESSING_WORKERS", 2),
			PollInterval: r.duration("PROCESSING_POLL_INTERVAL", 10*time.Second),
			Timeout:      r.duration("PROCESSING_TIMEOUT", 2*time.Minute),
			MaxAttempts:  r.integer("PROCESSING_MAX_ATTEMPTS", 3),
			MaxPages:     r.integer("PROCESSING_MAX_PAGES", 2000),
			MaxChars:     r.integer("PROCESSING_MAX_CHARS", 5_000_000),
		},
		Retrieval: RetrievalConfig{
			TopK: r.integer("RETRIEVAL_TOP_K", 5),
		},
		SMTP: SMTPConfig{
			Host:     r.str("SMTP_HOST", ""),
			Port:     r.integer("SMTP_PORT", 587),
			Username: r.str("SMTP_USERNAME", ""),
			Password: r.str("SMTP_PASSWORD", ""),
			From:     r.str("SMTP_FROM", ""),
		},
	}

	cfg.validate(&r)
	if len(r.errs) > 0 {
		return nil, fmt.Errorf("invalid configuration:\n  - %s", strings.Join(r.errs, "\n  - "))
	}
	return cfg, nil
}

// placeholderSecret is the value shipped in .env.example; refusing it stops
// deployments from running with a publicly known secret.
const placeholderSecret = "replace_with_a_secure_random_secret"

func (c *Config) validate(r *reader) {
	switch c.App.Env {
	case EnvDevelopment, EnvProduction:
	default:
		r.fail("APP_ENV must be %q or %q, got %q", EnvDevelopment, EnvProduction, c.App.Env)
	}
	if c.App.Port < 1 || c.App.Port > 65535 {
		r.fail("APP_PORT must be between 1 and 65535")
	}
	if u, err := url.Parse(c.App.BaseURL); err != nil || u.Scheme == "" || u.Host == "" {
		r.fail("APP_BASE_URL must be an absolute URL such as https://studymate.example.com")
	}
	if c.DB.URL != "" {
		if u, err := url.Parse(c.DB.URL); err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
			r.fail("DATABASE_URL must be a postgres:// URL")
		}
	}
	switch {
	case c.Session.Secret == "":
		// already reported as missing
	case c.Session.Secret == placeholderSecret:
		r.fail("SESSION_SECRET is still the example value; generate one with `openssl rand -hex 32`")
	case len(c.Session.Secret) < 32:
		r.fail("SESSION_SECRET must be at least 32 characters")
	}
	if c.Session.Duration < time.Minute {
		r.fail("SESSION_DURATION must be at least 1m")
	}
	if c.Session.CleanupInterval < time.Minute {
		r.fail("SESSION_CLEANUP_INTERVAL must be at least 1m")
	}
	if c.Session.CookieName == "" {
		r.fail("SESSION_COOKIE_NAME must not be empty")
	}
	if c.Storage.DocumentPath == "" {
		r.fail("DOCUMENT_STORAGE_PATH must not be empty")
	}
	if c.Storage.MaxUploadBytes <= 0 {
		r.fail("MAX_UPLOAD_SIZE_MB must be positive")
	}
	if c.Processing.ChunkSize <= 0 {
		r.fail("CHUNK_SIZE must be positive")
	}
	if c.Processing.ChunkOverlap < 0 || c.Processing.ChunkOverlap >= c.Processing.ChunkSize {
		r.fail("CHUNK_OVERLAP must be at least 0 and smaller than CHUNK_SIZE")
	}
	if c.Processing.Workers < 1 || c.Processing.Workers > 32 {
		r.fail("PROCESSING_WORKERS must be between 1 and 32")
	}
	if c.Processing.PollInterval < time.Second {
		r.fail("PROCESSING_POLL_INTERVAL must be at least 1s")
	}
	if c.Processing.Timeout < 5*time.Second {
		r.fail("PROCESSING_TIMEOUT must be at least 5s")
	}
	if c.Processing.MaxAttempts < 1 || c.Processing.MaxAttempts > 10 {
		r.fail("PROCESSING_MAX_ATTEMPTS must be between 1 and 10")
	}
	if c.Processing.MaxPages < 1 {
		r.fail("PROCESSING_MAX_PAGES must be positive")
	}
	if c.Processing.MaxChars < c.Processing.ChunkSize {
		r.fail("PROCESSING_MAX_CHARS must be at least CHUNK_SIZE")
	}
	if c.Retrieval.TopK <= 0 {
		r.fail("RETRIEVAL_TOP_K must be positive")
	}
	if c.OpenAI.EmbeddingDimensions <= 0 {
		r.fail("OPENAI_EMBEDDING_DIMENSIONS must be positive")
	}
}

// reader wraps a lookup function and accumulates errors.
type reader struct {
	lookup LookupFunc
	errs   []string
}

func (r *reader) fail(format string, args ...any) {
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
}

func (r *reader) raw(key string) (string, bool) {
	v, ok := r.lookup(key)
	v = strings.TrimSpace(v)
	return v, ok && v != ""
}

func (r *reader) str(key, def string) string {
	if v, ok := r.raw(key); ok {
		return v
	}
	return def
}

func (r *reader) required(key string) string {
	v, ok := r.raw(key)
	if !ok {
		r.fail("%s is required", key)
	}
	return v
}

func (r *reader) integer(key string, def int) int {
	v, ok := r.raw(key)
	if !ok {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		r.fail("%s must be an integer, got %q", key, v)
		return def
	}
	return n
}

func (r *reader) duration(key string, def time.Duration) time.Duration {
	v, ok := r.raw(key)
	if !ok {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		r.fail("%s must be a duration such as 30m or 24h, got %q", key, v)
		return def
	}
	return d
}

func (r *reader) logLevel(key string, def slog.Level) slog.Level {
	v, ok := r.raw(key)
	if !ok {
		return def
	}
	var lvl slog.Level
	if err := lvl.UnmarshalText([]byte(v)); err != nil {
		r.fail("%s must be one of debug, info, warn, error, got %q", key, v)
		return def
	}
	return lvl
}
