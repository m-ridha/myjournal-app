package connection

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

const (
	// MCPClientLifetime bounds how long stateless DCR client_id values stay valid.
	MCPClientLifetime = 90 * 24 * time.Hour
	// MCPAuthCodeLifetime bounds single-use MCP OAuth authorization codes.
	MCPAuthCodeLifetime = 60 * time.Second
	// MCPAccessTokenLifetime bounds MCP Bearer access tokens before refresh.
	MCPAccessTokenLifetime = 1 * time.Hour

	MaxMCPClientNameBytes  = 64
	MaxMCPClientIDBytes    = 1024
	MaxMCPRedirectURIs     = 4
	MaxMCPRedirectURIBytes = 512
)

var (
	ErrInvalidMCPClient      = errors.New("invalid MCP client registration")
	ErrInvalidMCPRedirectURI = errors.New("invalid MCP redirect URI")
)

// MCPClient represents a stateless Dynamic Client Registration payload.
type MCPClient struct {
	ClientName   string    `json:"n,omitempty"`
	RedirectURIs []string  `json:"r"`
	IssuedAt     time.Time `json:"i"`
}

// ValidAt reports whether the stateless client registration satisfies bounds and age.
func (c MCPClient) ValidAt(now time.Time) bool {
	if len(c.ClientName) > MaxMCPClientNameBytes || len(c.RedirectURIs) == 0 || len(c.RedirectURIs) > MaxMCPRedirectURIs {
		return false
	}
	if c.IssuedAt.IsZero() || c.IssuedAt.After(now) || !now.Before(c.IssuedAt.Add(MCPClientLifetime)) {
		return false
	}
	for _, raw := range c.RedirectURIs {
		if ValidateRedirectURI(raw) != nil {
			return false
		}
	}
	return true
}

// MCPAuthorizeTx captures a pending MCP authorization transaction while the user signs in.
type MCPAuthorizeTx struct {
	ClientID      string    `json:"c"`
	RedirectURI   string    `json:"u"`
	State         string    `json:"s"`
	CodeChallenge string    `json:"h"`
	Resource      string    `json:"a"`
	Nonce         string    `json:"x"`
	AccountScope  string    `json:"k,omitempty"`
	IssuedAt      time.Time `json:"i"`
}

// ValidAt enforces the shared 10-minute pending-login window.
func (t MCPAuthorizeTx) ValidAt(now time.Time) bool {
	return t.ClientID != "" && t.RedirectURI != "" && t.CodeChallenge != "" && t.Nonce != "" && !t.IssuedAt.IsZero() && !t.IssuedAt.After(now) && now.Before(t.IssuedAt.Add(LoginLifetime))
}

// MCPAuthCode captures an encrypted single-use MCP authorization code.
type MCPAuthCode struct {
	ID            string    `json:"j"`
	Session       Session   `json:"g"`
	ClientID      string    `json:"c"`
	RedirectURI   string    `json:"u"`
	CodeChallenge string    `json:"h"`
	Resource      string    `json:"a"`
	ExpiresAt     time.Time `json:"e"`
}

// ValidAt checks code expiry and the underlying session's fixed 30-day lifetime.
func (c MCPAuthCode) ValidAt(now time.Time) bool {
	return c.ID != "" && c.ClientID != "" && c.RedirectURI != "" && c.CodeChallenge != "" && now.Before(c.ExpiresAt) && c.Session.ValidAt(now)
}

// MCPAccessToken captures a short-lived purpose-bound MCP Bearer token.
type MCPAccessToken struct {
	Session   Session   `json:"g"`
	ClientID  string    `json:"c"`
	Resource  string    `json:"a"`
	ExpiresAt time.Time `json:"e"`
}

// ValidAt checks token expiry and the fixed 30-day session lifetime.
func (t MCPAccessToken) ValidAt(now time.Time) bool {
	return t.ClientID != "" && now.Before(t.ExpiresAt) && t.Session.ValidAt(now)
}

// MCPRefreshToken captures a 30-day refresh token bound to client, resource, and rotation family.
type MCPRefreshToken struct {
	Session    Session `json:"g"`
	ClientID   string  `json:"c"`
	Resource   string  `json:"a"`
	FamilyID   string  `json:"f"`
	Generation int     `json:"n"`
}

// ValidAt enforces the underlying session's fixed 30-day lifetime and family generation.
func (t MCPRefreshToken) ValidAt(now time.Time) bool {
	return t.ClientID != "" && t.FamilyID != "" && t.Generation > 0 && t.Session.ValidAt(now)
}

// BoundAccessExpiry caps a 1-hour access token so it never exceeds Session.IssuedAt + 30d.
func BoundAccessExpiry(sessionIssuedAt, now time.Time) time.Time {
	sessionLimit := sessionIssuedAt.Add(Lifetime)
	tokenLimit := now.Add(MCPAccessTokenLifetime)
	if tokenLimit.After(sessionLimit) {
		return sessionLimit
	}
	return tokenLimit
}

// BoundRefreshExpiry returns the fixed 30-day session ceiling.
func BoundRefreshExpiry(sessionIssuedAt time.Time) time.Time {
	return sessionIssuedAt.Add(Lifetime)
}

// ValidateClientRegistration checks DCR metadata constraints before issuing client_id.
func ValidateClientRegistration(name string, redirectURIs []string) error {
	if len(name) > MaxMCPClientNameBytes || len(redirectURIs) == 0 || len(redirectURIs) > MaxMCPRedirectURIs {
		return ErrInvalidMCPClient
	}
	for _, raw := range redirectURIs {
		if err := ValidateRedirectURI(raw); err != nil {
			return err
		}
	}
	return nil
}

// ValidateRedirectURI permits HTTPS non-IP hosts or exact loopback HTTP redirect URIs.
func ValidateRedirectURI(raw string) error {
	if raw == "" || len(raw) > MaxMCPRedirectURIBytes || !isValidRFC3986ASCII(raw) || strings.ContainsAny(raw, "#\"\\") {
		return ErrInvalidMCPRedirectURI
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.User != nil || parsed.Fragment != "" {
		return ErrInvalidMCPRedirectURI
	}
	host := parsed.Hostname()
	if host == "" {
		return ErrInvalidMCPRedirectURI
	}
	switch parsed.Scheme {
	case "https":
		normalized := strings.TrimSuffix(host, ".")
		if _, err := netip.ParseAddr(normalized); err == nil {
			return ErrInvalidMCPRedirectURI
		}
		return nil
	case "http":
		if IsLoopbackHost(host) {
			return nil
		}
		return ErrInvalidMCPRedirectURI
	default:
		return ErrInvalidMCPRedirectURI
	}
}

// VerifyPKCES256 verifies an RFC 7636 S256 verifier against a base64url challenge.
func VerifyPKCES256(verifier, challenge string) bool {
	if len(verifier) < 43 || len(verifier) > 128 || len(challenge) != 43 {
		return false
	}
	for i := 0; i < len(verifier); i++ {
		if !isPKCEUnreserved(verifier[i]) {
			return false
		}
	}
	sum := sha256.Sum256([]byte(verifier))
	computed := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(computed), []byte(challenge)) == 1
}

// IsValidPKCEChallenge reports whether challenge matches base64url(SHA-256) encoding length/alphabet.
func IsValidPKCEChallenge(challenge string) bool {
	if len(challenge) != 43 {
		return false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(challenge)
	return err == nil && len(decoded) == sha256.Size && base64.RawURLEncoding.EncodeToString(decoded) == challenge
}

func isValidRFC3986ASCII(raw string) bool {
	for i := 0; i < len(raw); i++ {
		if raw[i] <= 0x20 || raw[i] >= 0x7f {
			return false
		}
	}
	return true
}

func isPKCEUnreserved(ch byte) bool {
	return (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '.' || ch == '_' || ch == '~'
}
