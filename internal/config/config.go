// Package config handles loading and validation of onWatch configuration.
// It loads from .env files, environment variables, and CLI flags.
package config

import (
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/joho/godotenv"
)

const (
	maxLogFileBytes = 50 * 1024 * 1024
	maxLogBackups   = 3
)

// alibabaRegionPattern bounds the Alibaba console region to a lowercase slug.
// It must stay in step with the dashboard validator (alibabaRegionPattern in
// internal/web): the region is embedded in the console page URL.
var alibabaRegionPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,31}$`)

// Config holds all application configuration.
//
// Runtime code (web handlers, agent factories) shares one Config that the
// settings-save path mutates. The write paths take Lock; code that copies or
// reads provider credentials for a new agent should use Snapshot (or RLock) so
// it cannot race a concurrent save. Configuration built once at startup and
// never mutated (tests, loadFromEnvAndFlags) needs no locking.
//
// mu is a pointer so a struct copy (`*cfg`, Snapshot) shares the original's
// lock instead of copying a fresh, useless one. It is allocated lazily and
// safely by ensureMu.
type Config struct {
	mu *sync.RWMutex

	MistralEnabled        bool
	MistralDisabled       bool
	MistralAuthCookie     string
	MistralAuthMode       string
	MistralBrowser        string
	MistralBrowserProfile string
	MistralRetention      time.Duration // MISTRAL_RETENTION (example: 2160h, 0 disables pruning)

	// Synthetic provider configuration
	SyntheticAPIKey string // SYNTHETIC_API_KEY

	// Z.ai provider configuration
	ZaiAPIKey  string // ZAI_API_KEY
	ZaiBaseURL string // ZAI_BASE_URL (auto-selected based on ZaiRegion)
	ZaiRegion  string // ZAI_REGION ( "global" | "cn", default: "global" )

	// Anthropic provider configuration
	AnthropicToken     string // ANTHROPIC_TOKEN or auto-detected
	AnthropicAutoToken bool   // true if token was auto-detected
	AnthropicSource    string // ANTHROPIC_SOURCE: "auto" (default), "statusline", "api"
	// AnthropicConfigDirs lists extra Claude Code config dirs to track
	// (ANTHROPIC_CONFIG_DIRS), for logins kept apart with CLAUDE_CONFIG_DIR.
	AnthropicConfigDirs []string
	// AnthropicHasAccounts is true when profile accounts exist
	// (ANTHROPIC_TOKEN_<NAME> or <data dir>/anthropic-profiles/*.json).
	AnthropicHasAccounts bool

	// Copilot provider configuration
	CopilotToken string // COPILOT_TOKEN (GitHub PAT with copilot scope)

	// Codex provider configuration
	CodexToken       string // CODEX_TOKEN or auto-detected
	CodexAutoToken   bool   // true if token was auto-detected
	CodexAutoSource  string // "codex" | "opencode" when auto-detected (display/logging)
	CodexHasProfiles bool   // true if saved profiles exist (enables bootstrap without token)
	OpenCodeEnabled  bool   // OPENCODE_ENABLED=true: track ChatGPT via OpenCode auth.json (feeds Codex)
	// OpenCode Go provider configuration
	OpenCodeGoWorkspaceID string // OPENCODE_GO_WORKSPACE_ID
	OpenCodeGoAuthCookie  string // OPENCODE_GO_AUTH_COOKIE: __Host-console_session cookie value (or a full cookie header)
	OpenCodeGoAPIKey      string // OPENCODE_GO_API_KEY: console service-account key (preferred over the session cookie)
	OpenCodeGoBaseURL     string // OPENCODE_GO_BASE_URL override for proxy setups (default https://opencode.ai)
	// Ollama Cloud provider configuration
	OllamaAPIKey       string  // OLLAMA_API_KEY from ollama.com/settings/keys
	OllamaMonthlyLimit float64 // OLLAMA_MONTHLY_LIMIT: monthly included-credit display limit in USD (0 = API; legacy windows unaffected)
	OllamaResetDay     int     // OLLAMA_RESET_DAY: monthly reset day override 1-31 at 00:00 UTC (0 = API; legacy windows unaffected)
	// Muse coding-plan provider configuration (auto-detected from `muse login` or META_API_KEY)
	MuseAPIKey           string // META_API_KEY or auto-detected Muse login key
	MuseAutoToken        bool   // true if key was auto-detected from local Muse credentials
	MuseModel            string // META_MUSE_MODEL or Muse settings model (default muse-spark-1.3)
	MuseEnabled          bool   // true if MUSE_ENABLED=true or key present (unless explicitly false)
	MuseBaseURL          string // MUSE_BASE_URL override for proxy setups (default https://api.meta.ai)
	MuseDisabled         bool   // true if MUSE_ENABLED=false explicitly opted out
	CodexShowAvailable   string // CODEX_SHOW_AVAILABLE: "usage" | "available", default "usage" (Codex-specific override)
	CodexAutoStart5h     bool   // CODEX_AUTO_START_5H: auto-send a starter ping when the 5h window resets (Beta, default off)
	CodexAutoStart7d     bool   // CODEX_AUTO_START_7D: auto-send a starter ping when the weekly window resets (Beta, default off)
	AnthropicAutoStart5h bool   // ANTHROPIC_AUTO_START_5H: start Claude's five-hour session when none is running (Beta, default off)
	DisplayMode          string // ONWATCH_DISPLAY_MODE: "usage" | "available", default "usage" (global, applies to all providers)

	// Antigravity provider configuration (auto-detected from local process)
	AntigravityBaseURL   string // ANTIGRAVITY_BASE_URL (for Docker)
	AntigravityCSRFToken string // ANTIGRAVITY_CSRF_TOKEN (for Docker)
	AntigravityEnabled   bool   // true if auto-detection should be attempted
	AntigravitySource    string // ANTIGRAVITY_SOURCE: "ide" | "cli" | "both" (default "both")

	// MiniMax provider configuration
	MiniMaxAPIKey string // MINIMAX_API_KEY
	MiniMaxRegion string // MINIMAX_REGION ( "global" | "cn", default: "global" )

	// OpenRouter provider configuration
	OpenRouterAPIKey string // OPENROUTER_API_KEY

	// Moonshot provider configuration
	MoonshotAPIKey  string // MOONSHOT_API_KEY
	MoonshotBaseURL string // MOONSHOT_BASE_URL override for proxy setups (default https://api.moonshot.ai)

	// DeepSeek provider configuration
	DeepSeekAPIKey  string // DEEPSEEK_API_KEY
	DeepSeekBaseURL string // DEEPSEEK_BASE_URL override for proxy setups (default https://api.deepseek.com)

	// Gemini provider configuration (auto-detected from ~/.gemini/oauth_creds.json or env vars)
	GeminiEnabled      bool   // true if auto-detected or GEMINI_ENABLED=true
	GeminiAutoToken    bool   // true if token was auto-detected
	GeminiRefreshToken string // GEMINI_REFRESH_TOKEN (for Docker/headless)
	GeminiAccessToken  string // GEMINI_ACCESS_TOKEN (for Docker/headless)

	// Cursor provider configuration (auto-detected from Cursor Desktop SQLite or keychain)
	CursorToken     string // CURSOR_TOKEN or auto-detected
	CursorAutoToken bool   // true if token was auto-detected

	// Grok provider configuration (auto-detected from ~/.grok/auth.json or $GROK_HOME/auth.json)
	GrokToken     string // GROK_TOKEN or auto-detected bearer from auth.json
	GrokAutoToken bool   // true if token was auto-detected from local grok auth
	GrokEnabled   bool   // true if GROK_ENABLED=true or token present (unless explicitly false)

	// Kimi Code provider (auto-detected from ~/.kimi-code/credentials/kimi-code.json)
	KimiToken     string // KIMI_TOKEN / KIMI_CODE_TOKEN or auto-detected OAuth access token
	KimiAutoToken bool   // true if token was auto-detected from local kimi-code credentials
	KimiEnabled   bool   // true if KIMI_ENABLED/KIMI_CODE_ENABLED=true or credentials present

	// Command Code provider configuration (auto-detected from the Command Code
	// CLI auth file, the pi / OMP agent stores, or COMMAND_CODE_API_KEY)
	CommandCodeAPIKey    string // COMMAND_CODE_API_KEY / COMMANDCODE_API_KEY or auto-detected
	CommandCodeAutoToken bool   // true if the key was auto-detected from a local auth file
	CommandCodeEnabled   bool   // true if a key is present or COMMANDCODE_ENABLED=true
	CommandCodeDisabled  bool   // true if COMMANDCODE_ENABLED=false explicitly opted out
	CommandCodeBaseURL   string // COMMANDCODE_BASE_URL override for proxy setups

	ZenmuxManagementAPIKey string // ZENMUX_MANAGEMENT_API_KEY
	ZenmuxDisabled         bool   // explicit ZENMUX_ENABLED=false

	// LiteLLM proxy: a virtual key's budget and its team's budget.
	LiteLLMAPIKey   string // LITELLM_PROXY_API_KEY / LITELLM_API_KEY
	LiteLLMBaseURL  string // LITELLM_PROXY_API_BASE / LITELLM_API_BASE (default http://localhost:4000)
	LiteLLMDisabled bool   // explicit LITELLM_ENABLED=false

	// Alibaba Cloud Model Studio Token Plan provider (browser session cookies)
	AlibabaCookies     string // ALIBABA_COOKIES (Cookie header or Netscape cookies.txt text)
	AlibabaCookiesFile string // ALIBABA_COOKIES_FILE (path to a cookie export, loaded in main)
	AlibabaRegion      string // ALIBABA_REGION (default: ap-southeast-1)
	AlibabaEnabled     bool   // true if cookies are present or ALIBABA_ENABLED=true
	AlibabaDisabled    bool   // true if ALIBABA_ENABLED=false explicitly opted out

	// Custom API Integrations telemetry ingestion
	APIIntegrationsEnabled   bool          // ONWATCH_API_INTEGRATIONS_ENABLED (default: true)
	APIIntegrationsDir       string        // ONWATCH_API_INTEGRATIONS_DIR (default: ~/.onwatch/api-integrations or /data/api-integrations)
	APIIntegrationsRetention time.Duration // ONWATCH_API_INTEGRATIONS_RETENTION (example: 720h, 0 disables pruning)

	// Shared configuration
	PollInterval       time.Duration // ONWATCH_POLL_INTERVAL (seconds → Duration)
	Port               int           // ONWATCH_PORT
	Host               string        // ONWATCH_HOST (bind address, default: 0.0.0.0)
	SecureCookies      bool          // ONWATCH_SECURE_COOKIES (set Secure flag on cookies)
	AdminUser          string        // ONWATCH_ADMIN_USER
	AdminPass          string        // ONWATCH_ADMIN_PASS
	AdminPassHash      string        // SHA-256 hash of password (set after DB check)
	DBPath             string        // ONWATCH_DB_PATH
	DBPathExplicit     bool          // true if user explicitly set --db or ONWATCH_DB_PATH
	LogLevel           string        // ONWATCH_LOG_LEVEL
	LogFormat          string        // ONWATCH_LOG_FORMAT: text (default), txt, fmt, or json
	MetricsToken       string        // ONWATCH_METRICS_TOKEN (bearer token for /metrics endpoint)
	SessionIdleTimeout time.Duration // ONWATCH_SESSION_IDLE_TIMEOUT (seconds → Duration)
	BasePath           string        // ONWATCH_BASE_PATH (subdirectory hosting, e.g. "/onwatch")
	AuthMode           string        // ONWATCH_AUTH_MODE: "local" (default) or "trusted_proxy"
	TrustedProxyCIDRs  []string      // ONWATCH_TRUSTED_PROXY_CIDRS (comma-separated CIDRs or IPs)
	TrustedUserHeader  string        // ONWATCH_TRUSTED_USER_HEADER (default: X-Forwarded-User)
	DebugMode          bool          // --debug flag (foreground mode)
	DebugStdout        bool          // --debugstdout flag (foreground + all logs to stdout)
	TestMode           bool          // --test flag (test mode isolation)
}

// ensureMu lazily allocates the lock. Config values are routinely built as
// `&config.Config{...}` with no constructor, so the lock cannot be created
// eagerly; a data race on a *sync.RWMutex field is itself a race, so the
// allocation is guarded by the package-level muInit.
var muInit sync.Mutex

func (c *Config) ensureMu() *sync.RWMutex {
	muInit.Lock()
	defer muInit.Unlock()
	if c.mu == nil {
		c.mu = &sync.RWMutex{}
	}
	return c.mu
}

// WriteLock and WriteUnlock guard a batch of writes to the shared runtime
// config. They are deliberately not named Lock/Unlock: a type with those exact
// methods is treated as a lock by go vet's copylocks check, which would flag
// every legitimate Config copy (Snapshot, `*cfg`).
func (c *Config) WriteLock() { c.ensureMu().Lock() }

// WriteUnlock releases the write lock taken by WriteLock.
func (c *Config) WriteUnlock() { c.ensureMu().Unlock() }

// ReadLock and ReadUnlock guard a batch of reads of the shared runtime config.
func (c *Config) ReadLock() { c.ensureMu().RLock() }

// ReadUnlock releases the read lock taken by ReadLock.
func (c *Config) ReadUnlock() { c.ensureMu().RUnlock() }

// WithWrite runs fn while holding the config write lock, so a batch of field
// writes cannot interleave with a concurrent read or another write.
func (c *Config) WithWrite(fn func()) {
	mu := c.ensureMu()
	mu.Lock()
	defer mu.Unlock()
	fn()
}

// Snapshot returns a copy of the config taken under the read lock, sharing the
// original's lock so a later write to the copy also serializes. Agent factories
// use it to capture credentials for a fresh agent without racing a concurrent
// settings save.
func (c *Config) Snapshot() Config {
	mu := c.ensureMu()
	mu.RLock()
	defer mu.RUnlock()
	cp := *c
	cp.mu = mu
	return cp
}

// envWithFallback reads the primary env var, falling back to the legacy name.
// This provides backward compatibility for SYNTRACK_* → ONWATCH_* rename.
func envWithFallback(primary, fallback string) string {
	if v := os.Getenv(primary); v != "" {
		return v
	}
	return os.Getenv(fallback)
}

// expandTilde replaces a leading ~ with the user's home directory.
// Shell does this automatically, but Go's os.Getenv returns the literal ~.
func expandTilde(path string) string {
	if !strings.HasPrefix(path, "~/") {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return path
	}
	return filepath.Join(home, path[2:])
}

// flagValues holds parsed CLI flags.
type flagValues struct {
	interval    int
	port        int
	db          string
	logFormat   string
	debug       bool
	debugStdout bool
	test        bool
}

// Load reads configuration from .env file, environment variables, and CLI flags.
// Flags take precedence over environment variables.
func Load() (*Config, error) {
	return loadWithArgs(os.Args[1:])
}

// loadWithArgs loads config with specific arguments (for testing).
func loadWithArgs(args []string) (*Config, error) {
	flags := &flagValues{}

	// Parse CLI flags manually to avoid flag.ExitOnError in tests
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--debug":
			flags.debug = true
		case arg == "--debugstdout":
			flags.debug = true
			flags.debugStdout = true
		case arg == "--test":
			flags.test = true
		case strings.HasPrefix(arg, "--interval="):
			val := strings.TrimPrefix(arg, "--interval=")
			if v, err := strconv.Atoi(val); err == nil {
				flags.interval = v
			}
		case arg == "--interval":
			if i+1 < len(args) {
				if v, err := strconv.Atoi(args[i+1]); err == nil {
					flags.interval = v
					i++
				}
			}
		case strings.HasPrefix(arg, "--port="):
			val := strings.TrimPrefix(arg, "--port=")
			if v, err := strconv.Atoi(val); err == nil {
				flags.port = v
			}
		case arg == "--port":
			if i+1 < len(args) {
				if v, err := strconv.Atoi(args[i+1]); err == nil {
					flags.port = v
					i++
				}
			}
		case strings.HasPrefix(arg, "--db="):
			flags.db = strings.TrimPrefix(arg, "--db=")
		case arg == "--db":
			if i+1 < len(args) {
				flags.db = args[i+1]
				i++
			}
		case strings.HasPrefix(arg, "--log-format="):
			flags.logFormat = strings.TrimPrefix(arg, "--log-format=")
		case arg == "--log-format":
			if i+1 < len(args) {
				flags.logFormat = args[i+1]
				i++
			}
		}
	}

	return loadFromEnvAndFlags(flags)
}

// onwatchEnvKeys are the keys that identify an onwatch-specific .env file.
var onwatchEnvKeys = []string{
	"SYNTHETIC_API_KEY",
	"ZAI_API_KEY",
	"ANTHROPIC_TOKEN",
	"COPILOT_TOKEN",
	"CODEX_TOKEN",
	"OPENCODE_ENABLED",
	"OPENCODE_GO_WORKSPACE_ID",
	"OPENCODE_GO_AUTH_COOKIE",
	"OPENCODE_GO_API_KEY",
	"OPENCODE_GO_BASE_URL",
	"OPENCODE_HOME",
	"OLLAMA_API_KEY",
	"OLLAMA_MONTHLY_LIMIT",
	"OLLAMA_RESET_DAY",
	"META_API_KEY",
	"META_MUSE_MODEL",
	"MUSE_ENABLED",
	"MUSE_BASE_URL",
	"COMMAND_CODE_API_KEY",
	"COMMANDCODE_API_KEY",
	"COMMANDCODE_ENABLED",
	"COMMANDCODE_BASE_URL",
	"COMMANDCODE_AUTH_PATH",
	"ZENMUX_MANAGEMENT_API_KEY",
	"ZENMUX_ENABLED",
	"LITELLM_PROXY_API_KEY",
	"LITELLM_API_KEY",
	"LITELLM_PROXY_API_BASE",
	"LITELLM_API_BASE",
	"LITELLM_ENABLED",
	"ALIBABA_COOKIES",
	"ALIBABA_COOKIES_FILE",
	"ALIBABA_REGION",
	"ALIBABA_ENABLED",
	"ANTIGRAVITY_ENABLED",
	"MINIMAX_API_KEY",
	"OPENROUTER_API_KEY",
	"MOONSHOT_API_KEY",
	"MOONSHOT_BASE_URL",
	"DEEPSEEK_API_KEY",
	"DEEPSEEK_BASE_URL",
	"CURSOR_TOKEN",
	"GROK_TOKEN",
	"GROK_ENABLED",
	"GROK_HOME",
	"KIMI_TOKEN",
	"KIMI_CODE_TOKEN",
	"KIMI_ENABLED",
	"KIMI_CODE_ENABLED",
	"KIMI_CODE_CREDENTIALS",
	"KIMI_CREDENTIALS",
	"KIMI_CODE_HOME",
	"KIMI_CODE_BASE_URL",
	"KIMI_CODE_OAUTH_HOST",
	"KIMI_OAUTH_HOST",
	"GEMINI_ENABLED",
	"GEMINI_REFRESH_TOKEN",
	"GEMINI_ACCESS_TOKEN",
	"ONWATCH_",
}

// isOnwatchEnvFile checks if a file contains onwatch-specific configuration.
func isOnwatchEnvFile(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	content := string(data)
	for _, key := range onwatchEnvKeys {
		if strings.Contains(content, key) {
			return true
		}
	}
	return false
}

// loadEnvFile loads the .env file from the appropriate location.
// Priority:
//  1. ~/.onwatch/.env (standard install location)
//  2. ./.env (current directory) - only if it contains onwatch-specific keys
func loadEnvFile() {
	// Try standard install location first: ~/.onwatch/.env
	if home, err := os.UserHomeDir(); err == nil {
		standardPath := filepath.Join(home, ".onwatch", ".env")
		if _, err := os.Stat(standardPath); err == nil {
			if err := godotenv.Load(standardPath); err == nil {
				fmt.Fprintf(os.Stderr, "  config: loaded %s\n", standardPath)
				return
			}
		}
	}

	// Fallback to current directory .env - only if it's onwatch-specific
	localPath := ".env"
	if _, err := os.Stat(localPath); err == nil {
		if isOnwatchEnvFile(localPath) {
			if err := godotenv.Load(localPath); err == nil {
				fmt.Fprintf(os.Stderr, "  config: loaded %s\n", localPath)
				return
			}
		}
	}

	// No .env file found - will rely on environment variables
}

// loadFromEnvAndFlags combines environment variables with CLI flags.
func loadFromEnvAndFlags(flags *flagValues) (*Config, error) {
	// Load .env file from the appropriate location
	loadEnvFile()

	cfg := &Config{}

	// Synthetic provider
	cfg.SyntheticAPIKey = os.Getenv("SYNTHETIC_API_KEY")

	// Z.ai provider
	cfg.ZaiAPIKey = os.Getenv("ZAI_API_KEY")
	cfg.ZaiBaseURL = os.Getenv("ZAI_BASE_URL")
	cfg.ZaiRegion = strings.ToLower(strings.TrimSpace(os.Getenv("ZAI_REGION")))
	if cfg.ZaiRegion == "" {
		cfg.ZaiRegion = "global"
	}

	// Anthropic provider
	cfg.AnthropicToken = os.Getenv("ANTHROPIC_TOKEN")
	cfg.AnthropicSource = strings.ToLower(strings.TrimSpace(os.Getenv("ANTHROPIC_SOURCE")))
	if cfg.AnthropicSource == "" {
		cfg.AnthropicSource = "auto"
	}
	cfg.AnthropicConfigDirs = parseAnthropicConfigDirs(os.Getenv("ANTHROPIC_CONFIG_DIRS"))

	// Copilot provider
	cfg.CopilotToken = os.Getenv("COPILOT_TOKEN")

	// Codex provider
	cfg.CodexToken = strings.TrimSpace(os.Getenv("CODEX_TOKEN"))
	cfg.CodexShowAvailable = strings.ToLower(strings.TrimSpace(os.Getenv("CODEX_SHOW_AVAILABLE")))
	if cfg.CodexShowAvailable == "" {
		cfg.CodexShowAvailable = "usage"
	}
	// Validate display mode - only accept "usage" or "available"
	if cfg.CodexShowAvailable != "usage" && cfg.CodexShowAvailable != "available" {
		cfg.CodexShowAvailable = "usage"
	}
	// OpenCode feeds the Codex provider using ChatGPT OAuth stored by OpenCode.
	cfg.MistralEnabled = os.Getenv("MISTRAL_ENABLED") == "true"
	cfg.MistralDisabled = os.Getenv("MISTRAL_ENABLED") == "false"
	cfg.MistralAuthCookie = strings.TrimSpace(os.Getenv("MISTRAL_AUTH_COOKIE"))
	cfg.MistralBrowser = strings.TrimSpace(os.Getenv("MISTRAL_BROWSER"))
	cfg.MistralBrowserProfile = strings.TrimSpace(os.Getenv("MISTRAL_BROWSER_PROFILE"))
	cfg.MistralRetention = 90 * 24 * time.Hour
	if env := strings.TrimSpace(os.Getenv("MISTRAL_RETENTION")); env != "" {
		if env == "0" {
			cfg.MistralRetention = 0
		} else if v, err := time.ParseDuration(env); err == nil {
			cfg.MistralRetention = v
		}
	}
	cfg.OpenCodeEnabled = os.Getenv("OPENCODE_ENABLED") == "true"
	cfg.OpenCodeGoWorkspaceID = strings.TrimSpace(os.Getenv("OPENCODE_GO_WORKSPACE_ID"))
	cfg.OpenCodeGoAuthCookie = strings.TrimSpace(os.Getenv("OPENCODE_GO_AUTH_COOKIE"))
	cfg.OpenCodeGoAPIKey = strings.TrimSpace(os.Getenv("OPENCODE_GO_API_KEY"))
	cfg.OpenCodeGoBaseURL = strings.TrimSpace(os.Getenv("OPENCODE_GO_BASE_URL"))
	cfg.OllamaAPIKey = strings.TrimSpace(os.Getenv("OLLAMA_API_KEY"))
	if v := strings.TrimSpace(os.Getenv("OLLAMA_MONTHLY_LIMIT")); v != "" {
		if f, err := strconv.ParseFloat(strings.TrimPrefix(v, "$"), 64); err == nil && f > 0 {
			cfg.OllamaMonthlyLimit = f
		}
	}
	if v := strings.TrimSpace(os.Getenv("OLLAMA_RESET_DAY")); v != "" {
		if d, err := strconv.Atoi(v); err == nil && d >= 1 && d <= 31 {
			cfg.OllamaResetDay = d
		}
	}
	// Codex auto quota-starter (Beta): default off; the dashboard toggle in
	// provider_settings overrides these env-provided defaults at runtime.
	cfg.CodexAutoStart5h = os.Getenv("CODEX_AUTO_START_5H") == "true"
	cfg.CodexAutoStart7d = os.Getenv("CODEX_AUTO_START_7D") == "true"
	// Anthropic auto quota-starter (Beta, issue #162): same pattern, five-hour
	// window only.
	cfg.AnthropicAutoStart5h = os.Getenv("ANTHROPIC_AUTO_START_5H") == "true"

	// Global display mode (applies to all providers unless per-provider override)
	cfg.DisplayMode = strings.ToLower(strings.TrimSpace(os.Getenv("ONWATCH_DISPLAY_MODE")))
	if cfg.DisplayMode != "usage" && cfg.DisplayMode != "available" {
		cfg.DisplayMode = ""
	}

	// Antigravity provider (auto-detection, or manual via env vars for Docker)
	cfg.AntigravityBaseURL = os.Getenv("ANTIGRAVITY_BASE_URL")
	cfg.AntigravityCSRFToken = os.Getenv("ANTIGRAVITY_CSRF_TOKEN")
	// Enable Antigravity if: (1) manual config provided, or (2) ANTIGRAVITY_ENABLED=true, or (3) auto-detect
	if cfg.AntigravityBaseURL != "" || os.Getenv("ANTIGRAVITY_ENABLED") == "true" {
		cfg.AntigravityEnabled = true
	}
	// Data source preference: "ide" | "cli" | "both" (default "both").
	switch strings.ToLower(strings.TrimSpace(os.Getenv("ANTIGRAVITY_SOURCE"))) {
	case "ide":
		cfg.AntigravitySource = "ide"
	case "cli":
		cfg.AntigravitySource = "cli"
	default:
		cfg.AntigravitySource = "both"
	}

	// MiniMax provider
	cfg.MiniMaxAPIKey = strings.TrimSpace(os.Getenv("MINIMAX_API_KEY"))
	cfg.MiniMaxRegion = strings.ToLower(strings.TrimSpace(os.Getenv("MINIMAX_REGION")))
	if cfg.MiniMaxRegion == "" {
		cfg.MiniMaxRegion = "global"
	}

	// OpenRouter provider
	cfg.OpenRouterAPIKey = strings.TrimSpace(os.Getenv("OPENROUTER_API_KEY"))

	// Moonshot provider
	cfg.MoonshotAPIKey = strings.TrimSpace(os.Getenv("MOONSHOT_API_KEY"))
	cfg.MoonshotBaseURL = strings.TrimSpace(os.Getenv("MOONSHOT_BASE_URL"))

	// DeepSeek provider
	cfg.DeepSeekAPIKey = strings.TrimSpace(os.Getenv("DEEPSEEK_API_KEY"))
	cfg.DeepSeekBaseURL = strings.TrimSpace(os.Getenv("DEEPSEEK_BASE_URL"))

	// Gemini provider (auto-detected, env vars, or opt-out via GEMINI_ENABLED=false)
	cfg.GeminiRefreshToken = strings.TrimSpace(os.Getenv("GEMINI_REFRESH_TOKEN"))
	cfg.GeminiAccessToken = strings.TrimSpace(os.Getenv("GEMINI_ACCESS_TOKEN"))
	if os.Getenv("GEMINI_ENABLED") == "false" {
		cfg.GeminiEnabled = false
	} else if os.Getenv("GEMINI_ENABLED") == "true" || cfg.GeminiRefreshToken != "" || cfg.GeminiAccessToken != "" {
		cfg.GeminiEnabled = true
	}
	// File-based auto-detection is done later in main.go

	// Cursor provider (auto-detected from Cursor Desktop SQLite or keychain)
	cfg.CursorToken = strings.TrimSpace(os.Getenv("CURSOR_TOKEN"))

	// Grok provider (primary via ~/.grok/auth.json or GROK_HOME; explicit token for Docker)
	cfg.GrokToken = strings.TrimSpace(os.Getenv("GROK_TOKEN"))
	if os.Getenv("GROK_ENABLED") == "false" {
		cfg.GrokEnabled = false
	} else if os.Getenv("GROK_ENABLED") == "true" || cfg.GrokToken != "" {
		cfg.GrokEnabled = true
	}
	// File-based auto-detection (DetectGrokCredentials) happens later in main.go preflight

	// Kimi Code provider (primary via ~/.kimi-code credentials; explicit token for Docker)
	cfg.KimiToken = strings.TrimSpace(os.Getenv("KIMI_TOKEN"))
	if cfg.KimiToken == "" {
		cfg.KimiToken = strings.TrimSpace(os.Getenv("KIMI_CODE_TOKEN"))
	}
	kimiEnabledEnv := os.Getenv("KIMI_ENABLED")
	if kimiEnabledEnv == "" {
		kimiEnabledEnv = os.Getenv("KIMI_CODE_ENABLED")
	}
	if kimiEnabledEnv == "false" {
		cfg.KimiEnabled = false
	} else if kimiEnabledEnv == "true" || cfg.KimiToken != "" {
		cfg.KimiEnabled = true
	}
	// File-based auto-detection (DetectKimiCredentials) happens later in main.go preflight

	// Muse coding-plan provider (primary via `muse login` credentials; explicit key for Docker)
	cfg.MuseAPIKey = strings.TrimSpace(os.Getenv("META_API_KEY"))
	cfg.MuseModel = strings.TrimSpace(os.Getenv("META_MUSE_MODEL"))
	cfg.MuseBaseURL = strings.TrimSpace(os.Getenv("MUSE_BASE_URL"))
	if os.Getenv("MUSE_ENABLED") == "false" {
		cfg.MuseEnabled = false
		cfg.MuseDisabled = true
	} else if os.Getenv("MUSE_ENABLED") == "true" || cfg.MuseAPIKey != "" {
		cfg.MuseEnabled = true
	}
	// File-based auto-detection (DetectMuseCredentials) happens later in main.go preflight

	// Command Code provider (auto-detected from the local CLI / pi / OMP auth
	// stores). Polling reads billing endpoints only, so unlike Muse it costs
	// nothing per poll and can follow the other auto-detected providers.
	cfg.CommandCodeAPIKey = strings.TrimSpace(os.Getenv("COMMAND_CODE_API_KEY"))
	if cfg.CommandCodeAPIKey == "" {
		cfg.CommandCodeAPIKey = strings.TrimSpace(os.Getenv("COMMANDCODE_API_KEY"))
	}
	cfg.CommandCodeBaseURL = strings.TrimSpace(os.Getenv("COMMANDCODE_BASE_URL"))
	if os.Getenv("COMMANDCODE_ENABLED") == "false" {
		cfg.CommandCodeEnabled = false
		cfg.CommandCodeDisabled = true
	} else if os.Getenv("COMMANDCODE_ENABLED") == "true" || cfg.CommandCodeAPIKey != "" {
		cfg.CommandCodeEnabled = true
	}
	// File-based auto-detection (DetectCommandCodeCredentials) happens later in
	// main.go preflight.

	cfg.ZenmuxManagementAPIKey = strings.TrimSpace(os.Getenv("ZENMUX_MANAGEMENT_API_KEY"))
	cfg.ZenmuxDisabled = strings.EqualFold(strings.TrimSpace(os.Getenv("ZENMUX_ENABLED")), "false")

	// LiteLLM proxy. The LITELLM_PROXY_* names are the ones the LiteLLM SDK
	// reads for its litellm_proxy provider; the shorter names are fallbacks.
	cfg.LiteLLMAPIKey = firstNonEmptyEnv("LITELLM_PROXY_API_KEY", "LITELLM_API_KEY")
	cfg.LiteLLMBaseURL = firstNonEmptyEnv("LITELLM_PROXY_API_BASE", "LITELLM_API_BASE")
	cfg.LiteLLMDisabled = strings.EqualFold(strings.TrimSpace(os.Getenv("LITELLM_ENABLED")), "false")

	// Alibaba Token Plan provider (browser session cookies). The cookies file is
	// read in main when the default account is seeded, so a missing file does
	// not fail config loading.
	cfg.AlibabaCookies = strings.TrimSpace(os.Getenv("ALIBABA_COOKIES"))
	cfg.AlibabaCookiesFile = strings.TrimSpace(os.Getenv("ALIBABA_COOKIES_FILE"))
	cfg.AlibabaRegion = strings.TrimSpace(os.Getenv("ALIBABA_REGION"))
	if cfg.AlibabaRegion == "" {
		cfg.AlibabaRegion = "ap-southeast-1"
	} else if !alibabaRegionPattern.MatchString(cfg.AlibabaRegion) {
		// The region is embedded in the console page URL. The dashboard
		// validates it against the same pattern; an env value that does not
		// match falls back to the default rather than being carried into the
		// request path. The value is never echoed (it is untrusted input).
		fmt.Fprintf(os.Stderr, "  config: ignoring invalid ALIBABA_REGION, using ap-southeast-1\n")
		cfg.AlibabaRegion = "ap-southeast-1"
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("ALIBABA_ENABLED")), "false") {
		cfg.AlibabaEnabled = false
		cfg.AlibabaDisabled = true
	} else if strings.EqualFold(strings.TrimSpace(os.Getenv("ALIBABA_ENABLED")), "true") ||
		cfg.AlibabaCookies != "" || cfg.AlibabaCookiesFile != "" {
		cfg.AlibabaEnabled = true
	}

	// Custom API Integrations telemetry ingestion
	cfg.APIIntegrationsDir = strings.TrimSpace(os.Getenv("ONWATCH_API_INTEGRATIONS_DIR"))
	cfg.APIIntegrationsEnabled = true
	cfg.APIIntegrationsRetention = 60 * 24 * time.Hour
	if env := strings.ToLower(strings.TrimSpace(os.Getenv("ONWATCH_API_INTEGRATIONS_ENABLED"))); env != "" {
		cfg.APIIntegrationsEnabled = env == "true" || env == "1" || env == "yes" || env == "on"
	}
	if env := strings.TrimSpace(os.Getenv("ONWATCH_API_INTEGRATIONS_RETENTION")); env != "" {
		if env == "0" {
			cfg.APIIntegrationsRetention = 0
		} else if v, err := time.ParseDuration(env); err == nil {
			cfg.APIIntegrationsRetention = v
		}
	}

	// Poll Interval (seconds) - ONWATCH_* first, SYNTRACK_* fallback
	if flags.interval > 0 {
		cfg.PollInterval = time.Duration(flags.interval) * time.Second
	} else if env := envWithFallback("ONWATCH_POLL_INTERVAL", "SYNTRACK_POLL_INTERVAL"); env != "" {
		if v, err := strconv.Atoi(env); err == nil {
			cfg.PollInterval = time.Duration(v) * time.Second
		}
	}

	// Port
	if flags.port > 0 {
		cfg.Port = flags.port
	} else if env := envWithFallback("ONWATCH_PORT", "SYNTRACK_PORT"); env != "" {
		if v, err := strconv.Atoi(env); err == nil {
			cfg.Port = v
		}
	}

	// Admin credentials
	cfg.AdminUser = envWithFallback("ONWATCH_ADMIN_USER", "SYNTRACK_ADMIN_USER")
	cfg.AdminPass = envWithFallback("ONWATCH_ADMIN_PASS", "SYNTRACK_ADMIN_PASS")

	// DB Path
	if flags.db != "" {
		cfg.DBPath = expandTilde(flags.db)
		cfg.DBPathExplicit = true
	} else if envDB := envWithFallback("ONWATCH_DB_PATH", "SYNTRACK_DB_PATH"); envDB != "" {
		cfg.DBPath = expandTilde(envDB)
		cfg.DBPathExplicit = true
	}

	// Log Level
	cfg.LogLevel = envWithFallback("ONWATCH_LOG_LEVEL", "SYNTRACK_LOG_LEVEL")

	// Log Format (CLI flag overrides env var)
	if flags.logFormat != "" {
		cfg.LogFormat = flags.logFormat
	} else {
		cfg.LogFormat = os.Getenv("ONWATCH_LOG_FORMAT")
	}

	// Metrics token for Prometheus endpoint
	cfg.MetricsToken = os.Getenv("ONWATCH_METRICS_TOKEN")

	// Host (bind address)
	cfg.Host = envWithFallback("ONWATCH_HOST", "SYNTRACK_HOST")

	// Secure Cookies
	if env := envWithFallback("ONWATCH_SECURE_COOKIES", "SYNTRACK_SECURE_COOKIES"); env != "" {
		cfg.SecureCookies = strings.ToLower(env) == "true" || env == "1"
	}

	// Base Path (subdirectory hosting, e.g. "/onwatch")
	cfg.BasePath = strings.TrimSpace(os.Getenv("ONWATCH_BASE_PATH"))

	// Dashboard auth mode (local login vs trusted reverse proxy)
	cfg.AuthMode = strings.ToLower(strings.TrimSpace(os.Getenv("ONWATCH_AUTH_MODE")))
	if env := strings.TrimSpace(os.Getenv("ONWATCH_TRUSTED_PROXY_CIDRS")); env != "" {
		for _, part := range strings.Split(env, ",") {
			if p := strings.TrimSpace(part); p != "" {
				cfg.TrustedProxyCIDRs = append(cfg.TrustedProxyCIDRs, p)
			}
		}
	}
	cfg.TrustedUserHeader = strings.TrimSpace(os.Getenv("ONWATCH_TRUSTED_USER_HEADER"))

	// Session Idle Timeout (seconds)
	if env := envWithFallback("ONWATCH_SESSION_IDLE_TIMEOUT", "SYNTRACK_SESSION_IDLE_TIMEOUT"); env != "" {
		if v, err := strconv.Atoi(env); err == nil {
			cfg.SessionIdleTimeout = time.Duration(v) * time.Second
		}
	}

	// Debug mode (CLI flag only)
	cfg.DebugMode = flags.debug
	cfg.DebugStdout = flags.debugStdout

	// Test mode (CLI flag only)
	cfg.TestMode = flags.test

	// Apply defaults
	cfg.applyDefaults()

	// Validate configuration
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	return cfg, nil
}

// applyDefaults sets default values for empty config fields.
func (c *Config) applyDefaults() {
	if c.PollInterval == 0 {
		c.PollInterval = 120 * time.Second
	}
	if c.Port == 0 {
		c.Port = 9211
	}
	if c.AdminUser == "" {
		c.AdminUser = "admin"
	}
	if c.AdminPass == "" {
		c.AdminPass = DefaultAdminPass
	}
	if c.DBPath == "" {
		// Check if running in Docker and use /data/onwatch.db as default
		if c.IsDockerEnvironment() {
			c.DBPath = "/data/onwatch.db"
		} else {
			home, err := os.UserHomeDir()
			if err != nil || home == "" {
				c.DBPath = "./onwatch.db"
			} else {
				c.DBPath = filepath.Join(home, ".onwatch", "data", "onwatch.db")
			}
		}
	}
	if c.LogLevel == "" {
		c.LogLevel = "info"
	}
	c.LogFormat = strings.ToLower(strings.TrimSpace(c.LogFormat))
	switch c.LogFormat {
	case "json":
		// keep as-is
	case "text", "txt", "fmt":
		c.LogFormat = "text"
	default:
		c.LogFormat = "text"
	}
	// Normalize base path: ensure leading slash, no trailing slash, empty means root
	c.BasePath = strings.TrimRight(c.BasePath, "/")
	if c.BasePath != "" && !strings.HasPrefix(c.BasePath, "/") {
		c.BasePath = "/" + c.BasePath
	}
	if c.ZaiBaseURL == "" {
		if c.ZaiRegion == "cn" {
			c.ZaiBaseURL = "https://open.bigmodel.cn/api"
		} else {
			c.ZaiBaseURL = "https://api.z.ai/api"
		}
	}
	if c.SessionIdleTimeout == 0 {
		c.SessionIdleTimeout = 600 * time.Second
	}
	if c.AuthMode == "" {
		c.AuthMode = AuthModeLocal
	}
	if c.TrustedUserHeader == "" {
		c.TrustedUserHeader = "X-Forwarded-User"
	}
	if c.APIIntegrationsDir == "" {
		if c.IsDockerEnvironment() {
			c.APIIntegrationsDir = "/data/api-integrations"
		} else {
			home, err := os.UserHomeDir()
			if err != nil || home == "" {
				c.APIIntegrationsDir = "./api-integrations"
			} else {
				c.APIIntegrationsDir = filepath.Join(home, ".onwatch", "api-integrations")
			}
		}
	}
}

// Dashboard auth modes.
const (
	AuthModeLocal        = "local"         // built-in login form + Basic Auth (default)
	AuthModeTrustedProxy = "trusted_proxy" // trust identity headers from configured reverse proxies
)

// ParseTrustedProxyCIDRs parses trusted proxy entries into networks.
// Entries may be CIDRs ("172.30.0.0/16") or bare IPs ("127.0.0.1", "::1"),
// which are treated as single-host networks.
func ParseTrustedProxyCIDRs(entries []string) ([]*net.IPNet, error) {
	nets := make([]*net.IPNet, 0, len(entries))
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if _, ipNet, err := net.ParseCIDR(entry); err == nil {
			nets = append(nets, ipNet)
			continue
		}
		ip := net.ParseIP(entry)
		if ip == nil {
			return nil, fmt.Errorf("invalid trusted proxy CIDR or IP: %q", entry)
		}
		bits := 32
		if ip.To4() == nil {
			bits = 128
		}
		nets = append(nets, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
	}
	return nets, nil
}

// Validate checks the configuration for errors.
func (c *Config) Validate() error {
	// Validate Synthetic API key if provided
	if c.SyntheticAPIKey != "" && !strings.HasPrefix(c.SyntheticAPIKey, "syn_") {
		return fmt.Errorf("SYNTHETIC_API_KEY must start with 'syn_'")
	}

	// Poll interval bounds
	minInterval := 10 * time.Second
	maxInterval := 3600 * time.Second
	if c.PollInterval < minInterval {
		return fmt.Errorf("poll interval must be at least %v", minInterval)
	}
	if c.PollInterval > maxInterval {
		return fmt.Errorf("poll interval must be at most %v", maxInterval)
	}

	// Port range
	if c.Port < 1024 || c.Port > 65535 {
		return fmt.Errorf("port must be between 1024 and 65535")
	}

	// Auth mode: fail closed if trusted_proxy is misconfigured
	switch c.AuthMode {
	case AuthModeLocal:
	case AuthModeTrustedProxy:
		if len(c.TrustedProxyCIDRs) == 0 {
			return fmt.Errorf("ONWATCH_AUTH_MODE=trusted_proxy requires ONWATCH_TRUSTED_PROXY_CIDRS")
		}
		if _, err := ParseTrustedProxyCIDRs(c.TrustedProxyCIDRs); err != nil {
			return err
		}
	default:
		return fmt.Errorf("invalid ONWATCH_AUTH_MODE %q (valid: %s, %s)", c.AuthMode, AuthModeLocal, AuthModeTrustedProxy)
	}
	if c.APIIntegrationsRetention < 0 {
		return fmt.Errorf("API integrations retention must be non-negative")
	}
	if c.MistralRetention < 0 {
		return fmt.Errorf("Mistral retention must be non-negative")
	}

	return nil
}

// AvailableProviders returns which providers are configured. It takes the read
// lock; callers already holding it must use availableProvidersLocked.
func (c *Config) AvailableProviders() []string {
	c.ReadLock()
	defer c.ReadUnlock()
	return c.availableProvidersLocked()
}

func (c *Config) availableProvidersLocked() []string {
	var providers []string
	if c.AnthropicToken != "" || c.AnthropicHasAccounts {
		providers = append(providers, "anthropic")
	}
	if c.SyntheticAPIKey != "" {
		providers = append(providers, "synthetic")
	}
	if c.ZaiAPIKey != "" {
		providers = append(providers, "zai")
	}
	if c.CopilotToken != "" {
		providers = append(providers, "copilot")
	}
	if c.CodexToken != "" || c.CodexHasProfiles || c.OpenCodeEnabled {
		providers = append(providers, "codex")
	}
	if c.AntigravityEnabled {
		providers = append(providers, "antigravity")
	}
	if c.MiniMaxAPIKey != "" {
		providers = append(providers, "minimax")
	}
	if c.OpenRouterAPIKey != "" {
		providers = append(providers, "openrouter")
	}
	if c.MoonshotAPIKey != "" {
		providers = append(providers, "moonshot")
	}
	if c.DeepSeekAPIKey != "" {
		providers = append(providers, "deepseek")
	}
	if c.GeminiEnabled {
		providers = append(providers, "gemini")
	}
	if c.CursorToken != "" {
		providers = append(providers, "cursor")
	}
	if c.GrokToken != "" || c.GrokEnabled {
		providers = append(providers, "grok")
	}
	if c.KimiToken != "" || c.KimiEnabled {
		providers = append(providers, "kimi")
	}
	if c.openCodeGoConfiguredLocked() {
		providers = append(providers, "opencode")
	}
	if c.OllamaAPIKey != "" {
		providers = append(providers, "ollama")
	}
	if c.MuseAPIKey != "" || c.MuseEnabled {
		providers = append(providers, "muse")
	}
	if c.CommandCodeAPIKey != "" || c.CommandCodeEnabled {
		providers = append(providers, "commandcode")
	}
	if c.hasProviderLocked("zenmux") {
		providers = append(providers, "zenmux")
	}
	if c.hasProviderLocked("litellm") {
		providers = append(providers, "litellm")
	}
	if c.hasProviderLocked("mistral") {
		providers = append(providers, "mistral")
	}
	if c.hasProviderLocked("alibaba") {
		providers = append(providers, "alibaba")
	}
	return providers
}

// HasProvider returns true if the given provider is configured. It takes the
// read lock; callers already holding it must use hasProviderLocked. A recursive
// RLock starves once a writer is queued, so the split matters.
func (c *Config) HasProvider(name string) bool {
	c.ReadLock()
	defer c.ReadUnlock()
	return c.hasProviderLocked(name)
}

// HasProviderLocked is hasProviderLocked for callers outside this package that
// already hold the read lock (for example a Handler's isProviderConfiguredLocked).
func (c *Config) HasProviderLocked(name string) bool { return c.hasProviderLocked(name) }

// OpenCodeGoConfiguredLocked is openCodeGoConfiguredLocked for callers outside
// this package that already hold the read lock.
func (c *Config) OpenCodeGoConfiguredLocked() bool { return c.openCodeGoConfiguredLocked() }

func (c *Config) hasProviderLocked(name string) bool {
	switch name {
	case "synthetic":
		return c.SyntheticAPIKey != ""
	case "zai":
		return c.ZaiAPIKey != ""
	case "anthropic":
		return c.AnthropicToken != "" || c.AnthropicHasAccounts
	case "copilot":
		return c.CopilotToken != ""
	case "codex":
		return c.CodexToken != "" || c.CodexHasProfiles || c.OpenCodeEnabled
	case "antigravity":
		return c.AntigravityEnabled
	case "minimax":
		return c.MiniMaxAPIKey != ""
	case "openrouter":
		return c.OpenRouterAPIKey != ""
	case "moonshot":
		return c.MoonshotAPIKey != ""
	case "deepseek":
		return c.DeepSeekAPIKey != ""
	case "gemini":
		return c.GeminiEnabled
	case "cursor":
		return c.CursorToken != ""
	case "grok":
		return c.GrokToken != "" || c.GrokEnabled
	case "kimi":
		return c.KimiToken != "" || c.KimiEnabled
	case "mistral":
		return !c.MistralDisabled && (c.MistralEnabled || c.MistralAuthCookie != "")
	case "opencode":
		return c.openCodeGoConfiguredLocked()
	case "ollama":
		return c.OllamaAPIKey != ""
	case "muse":
		// MuseEnabled is the only consent signal: it is set by an explicit
		// META_API_KEY, MUSE_ENABLED=true, or the setup wizard. A key merely
		// auto-detected from `muse login` must not start polling, because every
		// Muse poll spends a prompt from the user's own 5h window.
		return !c.MuseDisabled && c.MuseEnabled
	case "commandcode":
		// Every Command Code poll is a read-only billing GET, so a detected key
		// is enough; only an explicit opt-out disables it.
		return !c.CommandCodeDisabled && (c.CommandCodeAPIKey != "" || c.CommandCodeEnabled)
	case "zenmux":
		return !c.ZenmuxDisabled && strings.TrimSpace(c.ZenmuxManagementAPIKey) != ""
	case "litellm":
		return !c.LiteLLMDisabled && strings.TrimSpace(c.LiteLLMAPIKey) != ""
	case "alibaba":
		// Cookies (inline or file) or an explicit ALIBABA_ENABLED=true start the
		// provider; only an explicit opt-out disables it.
		return !c.AlibabaDisabled && (c.AlibabaEnabled || c.AlibabaCookies != "" || c.AlibabaCookiesFile != "")
	}
	return false
}

// HasMultipleProviders returns true if more than one provider is configured. It
// takes the read lock; callers already holding it must use the locked variant.
func (c *Config) HasMultipleProviders() bool {
	c.ReadLock()
	defer c.ReadUnlock()
	return c.hasMultipleProvidersLocked()
}

func (c *Config) hasMultipleProvidersLocked() bool {
	count := 0
	if c.SyntheticAPIKey != "" {
		count++
	}
	if c.ZaiAPIKey != "" {
		count++
	}
	if c.AnthropicToken != "" || c.AnthropicHasAccounts {
		count++
	}
	if c.CopilotToken != "" {
		count++
	}
	if c.CodexToken != "" || c.CodexHasProfiles || c.OpenCodeEnabled {
		count++
	}
	if c.AntigravityEnabled {
		count++
	}
	if c.MiniMaxAPIKey != "" {
		count++
	}
	if c.OpenRouterAPIKey != "" {
		count++
	}
	if c.MoonshotAPIKey != "" {
		count++
	}
	if c.DeepSeekAPIKey != "" {
		count++
	}
	if c.GeminiEnabled {
		count++
	}
	if c.CursorToken != "" {
		count++
	}
	if c.GrokToken != "" || c.GrokEnabled {
		count++
	}
	if c.KimiToken != "" || c.KimiEnabled {
		count++
	}
	if c.openCodeGoConfiguredLocked() {
		count++
	}
	if c.OllamaAPIKey != "" {
		count++
	}
	if c.MuseAPIKey != "" || c.MuseEnabled {
		count++
	}
	if c.CommandCodeAPIKey != "" || c.CommandCodeEnabled {
		count++
	}
	if c.hasProviderLocked("zenmux") {
		count++
	}
	if c.hasProviderLocked("litellm") {
		count++
	}
	if c.hasProviderLocked("mistral") {
		count++
	}
	if c.hasProviderLocked("alibaba") {
		count++
	}
	return count > 1
}

// HasBothProviders is an alias for HasMultipleProviders (backward compat).
func (c *Config) HasBothProviders() bool {
	return c.HasMultipleProviders()
}

// String returns a redacted string representation of the config.
func (c *Config) String() string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Config{\n")

	// Providers section
	fmt.Fprintf(&sb, "  Providers: %v,\n", c.AvailableProviders())

	// Redact Synthetic API key
	syntheticKeyDisplay := redactAPIKey(c.SyntheticAPIKey, "syn_")
	fmt.Fprintf(&sb, "  SyntheticAPIKey: %s,\n", syntheticKeyDisplay)

	// Redact Z.ai API key
	zaiKeyDisplay := redactAPIKey(c.ZaiAPIKey, "")
	fmt.Fprintf(&sb, "  ZaiAPIKey: %s,\n", zaiKeyDisplay)
	fmt.Fprintf(&sb, "  ZaiBaseURL: %s,\n", c.ZaiBaseURL)

	// Redact Anthropic token
	anthropicDisplay := redactAPIKey(c.AnthropicToken, "")
	fmt.Fprintf(&sb, "  AnthropicToken: %s,\n", anthropicDisplay)
	if c.AnthropicAutoToken {
		fmt.Fprintf(&sb, "  AnthropicAutoToken: true,\n")
	}

	// Redact Copilot token
	copilotDisplay := redactAPIKey(c.CopilotToken, "ghp_")
	fmt.Fprintf(&sb, "  CopilotToken: %s,\n", copilotDisplay)

	// Redact MiniMax token
	minimaxDisplay := redactAPIKey(c.MiniMaxAPIKey, "")
	fmt.Fprintf(&sb, "  MiniMaxAPIKey: %s,\n", minimaxDisplay)

	// Redact Moonshot token
	moonshotDisplay := redactAPIKey(c.MoonshotAPIKey, "")
	fmt.Fprintf(&sb, "  MoonshotAPIKey: %s,\n", moonshotDisplay)

	// Redact DeepSeek token
	deepseekDisplay := redactAPIKey(c.DeepSeekAPIKey, "")
	fmt.Fprintf(&sb, "  DeepSeekAPIKey: %s,\n", deepseekDisplay)

	fmt.Fprintf(&sb, "  APIIntegrationsEnabled: %v,\n", c.APIIntegrationsEnabled)
	fmt.Fprintf(&sb, "  APIIntegrationsDir: %s,\n", c.APIIntegrationsDir)
	fmt.Fprintf(&sb, "  APIIntegrationsRetention: %v,\n", c.APIIntegrationsRetention)
	fmt.Fprintf(&sb, "  MistralRetention: %v,\n", c.MistralRetention)

	// Redact Cursor token
	cursorDisplay := redactAPIKey(c.CursorToken, "")
	fmt.Fprintf(&sb, "  CursorToken: %s,\n", cursorDisplay)
	if c.CursorAutoToken {
		fmt.Fprintf(&sb, "  CursorAutoToken: true,\n")
	}

	// Redact Grok token
	grokDisplay := redactAPIKey(c.GrokToken, "")
	fmt.Fprintf(&sb, "  GrokToken: %s,\n", grokDisplay)
	if c.GrokAutoToken {
		fmt.Fprintf(&sb, "  GrokAutoToken: true,\n")
	}
	if c.GrokEnabled {
		fmt.Fprintf(&sb, "  GrokEnabled: true,\n")
	}

	// Redact Kimi token
	kimiDisplay := redactAPIKey(c.KimiToken, "")
	fmt.Fprintf(&sb, "  KimiToken: %s,\n", kimiDisplay)
	opencodeDisplay := redactAPIKey(c.OpenCodeGoAuthCookie, "")
	fmt.Fprintf(&sb, "  OpenCodeGoWorkspaceID: %s,\n", c.OpenCodeGoWorkspaceID)
	fmt.Fprintf(&sb, "  OpenCodeGoAuthCookie: %s,\n", opencodeDisplay)
	fmt.Fprintf(&sb, "  OpenCodeGoAPIKey: %s,\n", redactAPIKey(c.OpenCodeGoAPIKey, ""))
	fmt.Fprintf(&sb, "  OllamaAPIKey: %s,\n", redactAPIKey(c.OllamaAPIKey, ""))
	if c.OllamaMonthlyLimit > 0 {
		fmt.Fprintf(&sb, "  OllamaMonthlyLimit: %.2f,\n", c.OllamaMonthlyLimit)
	}
	if c.OllamaResetDay > 0 {
		fmt.Fprintf(&sb, "  OllamaResetDay: %d,\n", c.OllamaResetDay)
	}
	fmt.Fprintf(&sb, "  MuseAPIKey: %s,\n", redactAPIKey(c.MuseAPIKey, ""))
	if c.MuseAutoToken {
		fmt.Fprintf(&sb, "  MuseAutoToken: true,\n")
	}
	if c.MuseModel != "" {
		fmt.Fprintf(&sb, "  MuseModel: %s,\n", c.MuseModel)
	}
	if c.MuseEnabled {
		fmt.Fprintf(&sb, "  MuseEnabled: true,\n")
	}
	if c.ZenmuxManagementAPIKey != "" {
		fmt.Fprintln(&sb, "  ZenmuxManagementAPIKey: (set),")
	} else {
		fmt.Fprintln(&sb, "  ZenmuxManagementAPIKey: (not set),")
	}
	fmt.Fprintf(&sb, "  LiteLLMAPIKey: %s,\n", redactAPIKey(c.LiteLLMAPIKey, ""))
	if c.LiteLLMBaseURL != "" {
		// The address may carry credentials, which the client rejects but
		// String must not print either.
		fmt.Fprintln(&sb, "  LiteLLMBaseURL: (set),")
	}
	fmt.Fprintf(&sb, "  CommandCodeAPIKey: %s,\n", redactAPIKey(c.CommandCodeAPIKey, ""))
	if c.CommandCodeAutoToken {
		fmt.Fprintf(&sb, "  CommandCodeAutoToken: true,\n")
	}
	if c.CommandCodeEnabled {
		fmt.Fprintf(&sb, "  CommandCodeEnabled: true,\n")
	}
	if c.AlibabaCookies != "" {
		// Session cookies are fully redacted; a prefix/suffix would leak token bytes.
		fmt.Fprintf(&sb, "  AlibabaCookies: ***...***,\n")
	} else {
		fmt.Fprintf(&sb, "  AlibabaCookies: (not set),\n")
	}
	if c.AlibabaCookiesFile != "" {
		fmt.Fprintf(&sb, "  AlibabaCookiesFile: %s,\n", c.AlibabaCookiesFile)
	}
	if c.AlibabaRegion != "" {
		fmt.Fprintf(&sb, "  AlibabaRegion: %s,\n", c.AlibabaRegion)
	}
	if c.AlibabaEnabled {
		fmt.Fprintf(&sb, "  AlibabaEnabled: true,\n")
	}
	if c.KimiAutoToken {
		fmt.Fprintf(&sb, "  KimiAutoToken: true,\n")
	}
	if c.KimiEnabled {
		fmt.Fprintf(&sb, "  KimiEnabled: true,\n")
	}

	fmt.Fprintf(&sb, "  PollInterval: %v,\n", c.PollInterval)
	fmt.Fprintf(&sb, "  SessionIdleTimeout: %v,\n", c.SessionIdleTimeout)
	fmt.Fprintf(&sb, "  Port: %d,\n", c.Port)
	if c.BasePath != "" {
		fmt.Fprintf(&sb, "  BasePath: %s,\n", c.BasePath)
	}
	if c.AuthMode != "" && c.AuthMode != AuthModeLocal {
		fmt.Fprintf(&sb, "  AuthMode: %s,\n", c.AuthMode)
		fmt.Fprintf(&sb, "  TrustedProxyCIDRs: %s,\n", strings.Join(c.TrustedProxyCIDRs, " "))
		fmt.Fprintf(&sb, "  TrustedUserHeader: %s,\n", c.TrustedUserHeader)
	}
	fmt.Fprintf(&sb, "  AdminUser: %s,\n", c.AdminUser)
	fmt.Fprintf(&sb, "  AdminPass: ****,\n")
	fmt.Fprintf(&sb, "  DBPath: %s,\n", c.DBPath)
	fmt.Fprintf(&sb, "  LogLevel: %s,\n", c.LogLevel)
	fmt.Fprintf(&sb, "  LogFormat: %s,\n", c.LogFormat)
	fmt.Fprintf(&sb, "  DebugMode: %v,\n", c.DebugMode)
	fmt.Fprintf(&sb, "  DebugStdout: %v,\n", c.DebugStdout)
	fmt.Fprintf(&sb, "}")

	return sb.String()
}

// redactAPIKey masks the API key for display.
func redactAPIKey(key string, expectedPrefix string) string {
	if key == "" {
		return "(not set)"
	}

	if expectedPrefix != "" && !strings.HasPrefix(key, expectedPrefix) {
		return "***...***"
	}

	prefixLen := len(expectedPrefix)
	if len(key) <= prefixLen+7 {
		return expectedPrefix + "***...***"
	}

	// Show first 4 chars after prefix and last 3 chars
	return key[:prefixLen+4] + "***...***" + key[len(key)-3:]
}

// OpenRotatingLogFile opens a log file with size-based rotation.
// If the active file reaches 50MB, the chain is rotated before opening:
// path.2 -> path.3, path.1 -> path.2, path -> path.1.
func OpenRotatingLogFile(path string) (*os.File, error) {
	// A fresh install has no data directory yet; the daemon only creates it
	// later, after logging is up. Create it here so first start never fails
	// with "path not found" (seen on Windows in issue #117).
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, fmt.Errorf("failed to create log directory %s: %w", filepath.Dir(path), err)
	}
	if info, err := os.Stat(path); err == nil {
		if info.Size() >= maxLogFileBytes {
			oldest := fmt.Sprintf("%s.%d", path, maxLogBackups)
			if err := os.Remove(oldest); err != nil && !os.IsNotExist(err) {
				return nil, fmt.Errorf("failed to remove oldest log backup %s: %w", oldest, err)
			}
			for i := maxLogBackups - 1; i >= 1; i-- {
				src := fmt.Sprintf("%s.%d", path, i)
				dst := fmt.Sprintf("%s.%d", path, i+1)
				if err := os.Rename(src, dst); err != nil && !os.IsNotExist(err) {
					return nil, fmt.Errorf("failed to rotate log backup %s to %s: %w", src, dst, err)
				}
			}
			if err := os.Rename(path, path+".1"); err != nil && !os.IsNotExist(err) {
				return nil, fmt.Errorf("failed to rotate active log file %s: %w", path, err)
			}
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("failed to stat log file %s: %w", path, err)
	}

	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return nil, err
	}
	return file, nil
}

// LogWriter returns the appropriate log destination based on mode.
//
// --debugstdout: returns os.Stdout (everything to stdout for manual debugging)
// --debug:      returns .onwatch.log file (stdout gets only warn/error via separate handler)
// Docker:       returns os.Stdout (containers should log to stdout)
// Background:   returns .onwatch.log file
func (c *Config) LogWriter() (io.Writer, error) {
	// --debugstdout: all logs to stdout
	if c.DebugStdout {
		return os.Stdout, nil
	}

	// Docker mode: always log to stdout
	if c.IsDockerEnvironment() {
		return os.Stdout, nil
	}

	// All other modes (--debug, background): log to file
	return c.openLogFile()
}

// openLogFile opens the rotating log file for writing.
func (c *Config) openLogFile() (io.Writer, error) {
	logName := ".onwatch.log"
	if c.TestMode {
		logName = ".onwatch-test.log"
	}
	logPath := filepath.Join(filepath.Dir(c.DBPath), logName)

	file, err := OpenRotatingLogFile(logPath)
	if err != nil {
		return nil, fmt.Errorf("failed to open log file: %w", err)
	}

	return file, nil
}

// IsDockerEnvironment detects if running inside a container (Docker, Kubernetes, etc.).
// Checks for Docker indicators (/.dockerenv, DOCKER_CONTAINER env var) and
// Kubernetes indicators (KUBERNETES_SERVICE_HOST env var, service account mount).
func (c *Config) IsDockerEnvironment() bool {
	// Check for /.dockerenv file (Docker-specific indicator)
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return true
	}
	// Check for DOCKER_CONTAINER environment variable
	if os.Getenv("DOCKER_CONTAINER") != "" {
		return true
	}
	// Check for Kubernetes environment (containerd/CRI-O don't create /.dockerenv)
	if os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
		return true
	}
	// Check for Kubernetes service account mount (present in all k8s pods)
	if _, err := os.Stat("/var/run/secrets/kubernetes.io/serviceaccount"); err == nil {
		return true
	}
	return false
}

// DefaultAdminPass is the dashboard password used when ONWATCH_ADMIN_PASS is
// not set. It is printed on first start so nobody is locked out of a fresh
// install.
const DefaultAdminPass = "changeme"

// IsDefaultPassword returns true if ONWATCH_ADMIN_PASS is unset or still the
// default. It says nothing about the password stored in the database, which
// a user may have changed from the dashboard.
func (c *Config) IsDefaultPassword() bool {
	return c.AdminPass == DefaultAdminPass
}

// OpenCodeGoConfigured reports whether OpenCode Go tracking has credentials:
// a usage-API key (preferred) or the workspace ID + console session cookie pair.
// It takes the read lock; callers already holding it must use the locked form.
func (c *Config) OpenCodeGoConfigured() bool {
	c.ReadLock()
	defer c.ReadUnlock()
	return c.openCodeGoConfiguredLocked()
}

func (c *Config) openCodeGoConfiguredLocked() bool {
	return c.OpenCodeGoAPIKey != "" || (c.OpenCodeGoWorkspaceID != "" && c.OpenCodeGoAuthCookie != "")
}

// parseAnthropicConfigDirs splits ANTHROPIC_CONFIG_DIRS on the OS path list
// separator or commas and expands a leading ~. Validation (absolute, existing)
// happens where the dirs are used.
func parseAnthropicConfigDirs(raw string) []string {
	var dirs []string
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == os.PathListSeparator }) {
		dir := strings.TrimSpace(part)
		if dir == "~" || strings.HasPrefix(dir, "~/") || strings.HasPrefix(dir, `~\`) {
			if home, err := os.UserHomeDir(); err == nil && home != "" {
				dir = filepath.Join(home, dir[1:])
			}
		}
		if dir != "" {
			dirs = append(dirs, filepath.Clean(dir))
		}
	}
	return dirs
}

// firstNonEmptyEnv returns the first of the named variables that is set to a
// non-blank value, trimmed.
func firstNonEmptyEnv(names ...string) string {
	for _, name := range names {
		if value := strings.TrimSpace(os.Getenv(name)); value != "" {
			return value
		}
	}
	return ""
}
