package google

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/oauth2"
	goauth "golang.org/x/oauth2/google"
	"google.golang.org/api/idtoken"
	"google.golang.org/api/option"

	provider "myjournal-app/internal/core/connection"
)

const (
	maxCachedTokens   = 128
	requestTimeout    = 20 * time.Second
	revocationStripes = 4096
)

type keyedLockEntry struct {
	ch   chan struct{}
	refs int
}

// keyedLocks serializes concurrent operations per key and prunes idle entries
// so lock memory tracks active concurrency rather than lifetime account count.
type keyedLocks struct {
	mu      sync.Mutex
	entries map[string]*keyedLockEntry
}

func (l *keyedLocks) acquire(ctx context.Context, key string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	l.mu.Lock()
	if l.entries == nil {
		l.entries = make(map[string]*keyedLockEntry)
	}
	entry := l.entries[key]
	if entry == nil {
		entry = &keyedLockEntry{ch: make(chan struct{}, 1)}
		l.entries[key] = entry
	}
	entry.refs++
	l.mu.Unlock()

	releaseRef := func() {
		l.mu.Lock()
		entry.refs--
		if entry.refs == 0 && l.entries[key] == entry {
			delete(l.entries, key)
		}
		l.mu.Unlock()
	}

	select {
	case entry.ch <- struct{}{}:
		var once sync.Once
		return func() {
			once.Do(func() {
				<-entry.ch
				releaseRef()
			})
		}, nil
	case <-ctx.Done():
		releaseRef()
		return nil, ctx.Err()
	}
}

// Config carries the environment-derived Google OAuth configuration.
type Config struct {
	ClientID     string
	ClientSecret string
	BaseURL      string
	Scopes       []string
}

// Provider is the Google-backed provider used by the real application.
type Provider struct {
	cfg           Config
	endpoint      oauth2.Endpoint
	client        *http.Client
	validate      func(context.Context, string, string) (*idtoken.Payload, error)
	mu            sync.Mutex
	tokens        map[[32]byte]*oauth2.Token
	locks         keyedLocks
	mutations     keyedLocks
	revokedBefore [revocationStripes]atomic.Int64
}

var (
	_ provider.Provider       = (*Provider)(nil)
	_ provider.FolderLocator  = (*Provider)(nil)
	_ provider.GrantValidator = (*Provider)(nil)
)

// New constructs a Google OAuth and Drive provider and validates ID token
// verification setup eagerly at startup.
func New(cfg Config) (*Provider, error) {
	if len(cfg.Scopes) == 0 {
		cfg.Scopes = []string{"openid", "email", "profile", driveScope}
	}
	cfg.Scopes = append([]string(nil), cfg.Scopes...)
	p := &Provider{
		cfg:      cfg,
		endpoint: goauth.Endpoint,
		client:   &http.Client{Timeout: requestTimeout},
		tokens:   make(map[[32]byte]*oauth2.Token),
	}
	validator, err := idtoken.NewValidator(context.Background(), option.WithHTTPClient(p.client))
	if err != nil {
		return nil, fmt.Errorf("initialize google idtoken validator: %w", err)
	}
	p.validate = validator.Validate
	return p, nil
}

func (p *Provider) ID() string { return provider.GoogleID }

func (p *Provider) Name() string { return "Google" }

// Begin builds the Google OAuth authorization URL with PKCE and OIDC parameters.
func (p *Provider) Begin(_ context.Context, request provider.LoginRequest) (string, error) {
	if p.cfg.ClientID == "" || p.cfg.ClientSecret == "" || request.State == "" || request.Verifier == "" || request.Nonce == "" {
		return "", fmt.Errorf("google OAuth client configuration is missing")
	}

	cfg := p.oauthConfig()

	options := []oauth2.AuthCodeOption{
		oauth2.AccessTypeOffline,
		oauth2.S256ChallengeOption(request.Verifier),
		oauth2.SetAuthURLParam("nonce", request.Nonce),
	}
	if request.ForceConsent {
		options = append(options, oauth2.SetAuthURLParam("prompt", "consent"))
	}
	return cfg.AuthCodeURL(request.State, options...), nil
}

func (*Provider) RequiresLoginFlow() bool { return true }
