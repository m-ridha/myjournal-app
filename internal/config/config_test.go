package config

import (
	"encoding/base64"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"myjournal-app/internal/testutil"
)

func setConfigEnvironment(t *testing.T) {
	t.Helper()
	for _, key := range []string{"APP_BASE_URL", "PORT", "LOG_LEVEL", "SESSION_KEY", "COOKIE_SECURE", "PROVIDERS", "LOCAL_DATA_DIR", "GOOGLE_TEST_MODE", "PROXY_IP_SOURCE"} {
		previous, existed := os.LookupEnv(key)
		if err := os.Unsetenv(key); err != nil {
			t.Fatalf("Unsetenv(%s) error = %v", key, err)
		}
		t.Cleanup(func() {
			if existed {
				_ = os.Setenv(key, previous)
			} else {
				_ = os.Unsetenv(key)
			}
		})
	}
}

func validConfig() Config {
	return Config{
		BaseURL:    testutil.LocalBaseURL,
		Port:       3030,
		LogLevel:   "info",
		SessionKey: base64.StdEncoding.EncodeToString(make([]byte, 32)),
		Providers:  "local",
	}
}

func TestLoadDefaults(t *testing.T) {
	setConfigEnvironment(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Port != 3030 || cfg.BaseURL != "http://localhost:3030" || cfg.LogLevel != "info" || cfg.Providers != "local" {
		t.Fatalf("Load() defaults = %#v", cfg)
	}
	if err := cfg.Validate(); err == nil {
		t.Fatal("Validate() accepted a missing SESSION_KEY")
	}
}

func TestValidateAcceptsValidConfiguration(t *testing.T) {
	if err := validConfig().Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
}

func TestProviderIDsAreCanonical(t *testing.T) {
	for _, test := range []struct {
		name      string
		providers string
		want      []string
		setup     func(*Config)
	}{
		{name: "plain", providers: "local", want: []string{"local"}},
		{name: "leading tab", providers: "\tlocal", want: []string{"local"}},
		{name: "trailing newline", providers: "local\n", want: []string{"local"}},
		{
			name:      "mixed separators",
			providers: "google;\tlocal\n",
			want:      []string{"google", "local"},
			setup: func(cfg *Config) {
				cfg.GoogleTestMode = true
				cfg.GoogleClientID = "test-client"
				cfg.GoogleClientSecret = "test-secret"
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := validConfig()
			cfg.Providers = test.providers
			if test.setup != nil {
				test.setup(&cfg)
			}
			assert.Equal(t, test.want, cfg.ProviderIDs())
			require.NoError(t, cfg.Validate())
		})
	}
}

func TestValidateRejectsInvalidConfiguration(t *testing.T) {
	cases := []struct {
		name   string
		change func(*Config)
	}{
		{name: "invalid session key", change: func(cfg *Config) { cfg.SessionKey = "known-default" }},
		{name: "empty providers", change: func(cfg *Config) { cfg.Providers = " , ; " }},
		{name: "unknown provider", change: func(cfg *Config) { cfg.Providers = "gogle" }},
		{name: "invalid base URL", change: func(cfg *Config) { cfg.BaseURL = "localhost:3030" }},
		{name: "invalid log level", change: func(cfg *Config) { cfg.LogLevel = "verbose" }},
		{name: "local non-loopback origin", change: func(cfg *Config) { cfg.BaseURL = "https://journal.example.com" }},
		{name: "google without https", change: func(cfg *Config) {
			cfg.Providers = "google"
			cfg.CookieSecure = true
			cfg.GoogleClientID = "cid"
			cfg.GoogleClientSecret = "csec"
		}},
		{name: "google without secure cookie", change: func(cfg *Config) {
			cfg.BaseURL = "https://journal.example.com"
			cfg.Providers = "google"
			cfg.GoogleClientID = "cid"
			cfg.GoogleClientSecret = "csec"
		}},
		{name: "google with path", change: func(cfg *Config) {
			cfg.BaseURL = "https://journal.example.com/app"
			cfg.Providers = "google"
			cfg.CookieSecure = true
			cfg.GoogleClientID = "cid"
			cfg.GoogleClientSecret = "csec"
		}},
		{name: "google missing credentials", change: func(cfg *Config) {
			cfg.BaseURL = "https://journal.example.com"
			cfg.Providers = "google"
			cfg.CookieSecure = true
		}},
		{name: "google test mode non-loopback", change: func(cfg *Config) {
			cfg.BaseURL = "https://journal.example.com"
			cfg.Providers = "google"
			cfg.GoogleTestMode = true
			cfg.GoogleClientID = "cid"
			cfg.GoogleClientSecret = "csec"
		}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			cfg := validConfig()
			test.change(&cfg)
			if err := cfg.Validate(); err == nil {
				t.Fatal("Validate() error = nil, want error")
			}
		})
	}
}

func TestLoadRejectsInvalidEnvironmentValues(t *testing.T) {
	cases := []struct {
		name  string
		key   string
		value string
	}{
		{name: "port", key: "PORT", value: "not-a-port"},
		{name: "secure cookie", key: "COOKIE_SECURE", value: "ture"},
		{name: "explicitly empty providers", key: "PROVIDERS", value: "  "},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			setConfigEnvironment(t)
			t.Setenv(test.key, test.value)
			cfg, err := Load()
			if err == nil {
				err = cfg.Validate()
			}
			if err == nil {
				t.Fatal("Load() error = nil, want error")
			}
		})
	}
}

func TestGoogleTestModeConfiguration(t *testing.T) {
	setConfigEnvironment(t)
	t.Setenv("GOOGLE_TEST_MODE", "true")
	cfg, err := Load()
	if err != nil || !cfg.GoogleTestMode {
		t.Fatal("test mode not loaded")
	}
	t.Setenv("GOOGLE_TEST_MODE", "invalid")
	if _, err := Load(); err == nil {
		t.Fatal("invalid test mode accepted")
	}
}

func TestValidateAcceptsValidGoogleConfigurations(t *testing.T) {
	prod := validConfig()
	prod.BaseURL = "https://journal.example.com"
	prod.Providers = "google"
	prod.CookieSecure = true
	prod.GoogleClientID = "cid"
	prod.GoogleClientSecret = "csec"
	require.NoError(t, prod.Validate())
	assert.True(t, prod.IsHTTPS())

	testMode := validConfig()
	testMode.Providers = "google"
	testMode.GoogleTestMode = true
	testMode.GoogleClientID = "cid"
	testMode.GoogleClientSecret = "csec"
	require.NoError(t, testMode.Validate())
	assert.False(t, testMode.IsHTTPS())
}

func TestProxyIPSourceValidation(t *testing.T) {
	validSources := []string{"", ProxyIPNone, ProxyIPRightmostXFF, ProxyIPCFHeader, ProxyIPTrueClientIP, ProxyIPXRealIP}
	for _, src := range validSources {
		t.Run("valid_"+src, func(t *testing.T) {
			setConfigEnvironment(t)
			t.Setenv("SESSION_KEY", validConfig().SessionKey)
			t.Setenv("PROXY_IP_SOURCE", src)
			cfg, err := Load()
			require.NoError(t, err)
			require.NoError(t, cfg.Validate())
		})
	}
	for _, src := range []string{"leftmost-xff", "header:X-Forwarded-For", "bogus"} {
		t.Run("invalid_"+src, func(t *testing.T) {
			cfg := validConfig()
			cfg.ProxyIPSource = src
			assert.Error(t, cfg.Validate())
		})
	}
}
