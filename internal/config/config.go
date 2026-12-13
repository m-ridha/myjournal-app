package config

import (
	"encoding/base64"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"

	provider "myjournal-app/internal/core/connection"
)

// Config contains the application-level settings used by the server at startup.
type Config struct {
	BaseURL            string
	Port               int
	LogLevel           string
	SessionKey         string
	CookieSecure       bool
	Providers          string
	LocalDataDir       string
	GoogleTestMode     bool
	GoogleClientID     string
	GoogleClientSecret string
	ProxyIPSource      string
}

// Allowed values for ProxyIPSource.
const (
	ProxyIPNone         = "none"
	ProxyIPRightmostXFF = "rightmost-xff"
	ProxyIPCFHeader     = "header:CF-Connecting-IP"
	ProxyIPTrueClientIP = "header:True-Client-IP"
	ProxyIPXRealIP      = "header:X-Real-IP"
)

const (
	defaultBaseURL      = "http://localhost:3030"
	defaultPort         = 3030
	minPort             = 1
	maxPort             = 65535
	defaultLogLevel     = "info"
	defaultLocalDataDir = "./.devdata"
	sessionKeyBytes     = 32
)

func Load() (Config, error) {
	cfg := Config{
		GoogleClientID:     os.Getenv("GOOGLE_CLIENT_ID"),
		GoogleClientSecret: os.Getenv("GOOGLE_CLIENT_SECRET"),
		BaseURL:            defaultBaseURL,
		Port:               defaultPort,
		LogLevel:           defaultLogLevel,
		CookieSecure:       false,
		Providers:          provider.LocalID,
		LocalDataDir:       defaultLocalDataDir,
		ProxyIPSource:      ProxyIPNone,
	}

	if v, ok := os.LookupEnv("APP_BASE_URL"); ok {
		cfg.BaseURL = v
	}
	if v, ok := os.LookupEnv("PORT"); ok {
		port, err := strconv.Atoi(v)
		if err != nil || port < minPort || port > maxPort {
			return Config{}, fmt.Errorf("PORT must be an integer between %d and %d", minPort, maxPort)
		}
		cfg.Port = port
	}
	if v, ok := os.LookupEnv("LOG_LEVEL"); ok {
		cfg.LogLevel = v
	}
	if v, ok := os.LookupEnv("SESSION_KEY"); ok {
		cfg.SessionKey = v
	}
	if v, ok := os.LookupEnv("COOKIE_SECURE"); ok {
		secure, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("COOKIE_SECURE must be true or false")
		}
		cfg.CookieSecure = secure
	}
	if v, ok := os.LookupEnv("PROVIDERS"); ok {
		cfg.Providers = v
	}
	if v, ok := os.LookupEnv("LOCAL_DATA_DIR"); ok {
		cfg.LocalDataDir = v
	}
	if v, ok := os.LookupEnv("GOOGLE_TEST_MODE"); ok {
		enabled, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("GOOGLE_TEST_MODE must be true or false")
		}
		cfg.GoogleTestMode = enabled
	}
	if v, ok := os.LookupEnv("PROXY_IP_SOURCE"); ok {
		cfg.ProxyIPSource = strings.TrimSpace(v)
	}
	return cfg, nil
}

func (c Config) Validate() error {
	if c.BaseURL == "" {
		return fmt.Errorf("APP_BASE_URL is required")
	}
	baseURL, err := url.Parse(c.BaseURL)
	if err != nil || (baseURL.Scheme != "http" && baseURL.Scheme != "https") || baseURL.Hostname() == "" || baseURL.User != nil || baseURL.RawQuery != "" || baseURL.Fragment != "" {
		return fmt.Errorf("APP_BASE_URL must be an absolute http or https URL without credentials, query, or fragment")
	}
	if c.Port < minPort || c.Port > maxPort {
		return fmt.Errorf("PORT must be between %d and %d", minPort, maxPort)
	}
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("LOG_LEVEL must be debug, info, warn, or error")
	}
	key, err := base64.StdEncoding.DecodeString(c.SessionKey)
	if err != nil || len(key) != sessionKeyBytes {
		return fmt.Errorf("SESSION_KEY must be base64 encoding of exactly 32 random bytes")
	}
	if err := c.ValidateProviders(); err != nil {
		return err
	}
	switch c.ProxyIPSource {
	case "", ProxyIPNone, ProxyIPRightmostXFF, ProxyIPCFHeader, ProxyIPTrueClientIP, ProxyIPXRealIP:
	default:
		return fmt.Errorf("PROXY_IP_SOURCE must be none, rightmost-xff, or an allowlisted header source")
	}
	return nil
}

// ValidateProviders checks configured provider IDs and provider-specific startup invariants.
func (c Config) ValidateProviders() error {
	providers := c.ProviderIDs()
	if len(providers) == 0 {
		return fmt.Errorf("PROVIDERS is required")
	}
	seen := make(map[string]bool, len(providers))
	for _, name := range providers {
		if seen[name] {
			return fmt.Errorf("PROVIDERS contains duplicate provider %q", name)
		}
		seen[name] = true
		switch name {
		case provider.LocalID:
			if err := ValidateLoopbackURL(c.BaseURL); err != nil {
				return err
			}
		case provider.GoogleID:
			if err := c.validateGoogle(); err != nil {
				return err
			}
		case "":
			return fmt.Errorf("PROVIDERS contains an empty provider name")
		default:
			return fmt.Errorf("PROVIDERS contains an unsupported provider")
		}
	}
	return nil
}

func (c Config) validateGoogle() error {
	if c.GoogleTestMode {
		if err := ValidateLoopbackURL(c.BaseURL); err != nil {
			return fmt.Errorf("google test mode requires localhost: %w", err)
		}
	} else {
		origin, err := url.Parse(c.BaseURL)
		if err != nil || origin.Scheme != "https" || origin.Hostname() == "" || origin.User != nil || origin.Path != "" || origin.RawQuery != "" || origin.ForceQuery || origin.Fragment != "" {
			return fmt.Errorf("google requires an HTTPS origin without credentials, path, query or fragment")
		}
		if !c.CookieSecure {
			return fmt.Errorf("google HTTPS deployment requires COOKIE_SECURE=true")
		}
	}
	if c.GoogleClientID == "" || c.GoogleClientSecret == "" {
		return fmt.Errorf("google OAuth client configuration is missing")
	}
	return nil
}

// IsHTTPS reports whether BaseURL uses the https scheme.
func (c Config) IsHTTPS() bool {
	origin, err := url.Parse(c.BaseURL)
	return err == nil && origin.Scheme == "https"
}

// ProviderIDs parses and normalizes the configured provider list at startup so
// validation, registration and listener binding share the same canonical names.
func (c Config) ProviderIDs() []string {
	fields := strings.FieldsFunc(c.Providers, func(r rune) bool { return r == ',' || r == ' ' || r == ';' })
	providers := make([]string, 0, len(fields))
	for _, field := range fields {
		providers = append(providers, strings.TrimSpace(field))
	}
	return providers
}

// ValidateLoopbackURL restricts development-only providers to exact loopback hosts.
func ValidateLoopbackURL(raw string) error { return provider.ValidateLocalOrigin(raw) }
