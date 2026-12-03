// Package authsession adapts encrypted sessions to browser requests and cookies.
package authsession

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	provider "myjournal-app/internal/core/connection"
	"myjournal-app/internal/core/journal"
)

// Codec is the cookie serialization capability consumed by web delivery.
// Implementations preserve the authenticated session and login-flow purposes.
type Codec interface {
	Encode(provider.Session) (string, error)
	Decode(string) (provider.Session, error)
	EncodeLoginFlow(provider.LoginFlow) (string, error)
	DecodeLoginFlow(string) (provider.LoginFlow, error)
}

// MCPAuthorizeCodec seals and verifies stateless MCP OAuth client, transaction, and code payloads.
type MCPAuthorizeCodec interface {
	DecodeMCPClient(string) (provider.MCPClient, error)
	EncodeMCPAuthorizeTx(provider.MCPAuthorizeTx) (string, error)
	DecodeMCPAuthorizeTx(string) (provider.MCPAuthorizeTx, error)
	EncodeMCPAuthCode(provider.MCPAuthCode) (string, error)
}

const CookieName = "mj_session"
const LoginCookieName = "mj_oauth"
const LoginCookiePath = "/api/v1/auth/"
const MCPAuthCookieName = "mj_mcp_auth"

const MaxEncodedBytes = 3600
const MaxCookieBytes = 4096
const MaxMCPAuthorizeParams = 4096

// Read enforces the same session policy for HTML pages and API handlers.
func Read(r *http.Request, codec Codec, registry provider.Catalog, now time.Time) (provider.Session, error) {
	cookie, err := r.Cookie(CookieName)
	if err != nil || len(cookie.Value) > MaxCookieBytes {
		return provider.Session{}, journal.ErrAuthRequired
	}
	current, err := codec.Decode(cookie.Value)
	if err != nil || !current.ValidAt(now) {
		return provider.Session{}, journal.ErrAuthRequired
	}
	if _, ok := registry.Lookup(current.ProviderID); !ok {
		return provider.Session{}, journal.ErrAuthRequired
	}
	return current, nil
}

// Cookie builds an authenticated session cookie; an empty value clears it.
func Cookie(value string, issuedAt time.Time, secure bool) *http.Cookie {
	c := &http.Cookie{Name: CookieName, Value: value, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: secure, MaxAge: -1}
	if value != "" {
		c.Expires = issuedAt.Add(provider.Lifetime)
		c.MaxAge = int(provider.Lifetime.Seconds())
	}
	return c
}

// DraftScope identifies a provider/account independently of credentials and labels.
func DraftScope(current provider.Session) string {
	identity, _ := json.Marshal([2]string{current.ProviderID, current.AccountID})
	sum := sha256.Sum256(identity)
	return hex.EncodeToString(sum[:])
}

// MCPAuthCookie builds a pending MCP authorization cookie; an empty value clears it.
func MCPAuthCookie(value string, issuedAt time.Time, secure bool) *http.Cookie {
	c := &http.Cookie{
		Name:     MCPAuthCookieName,
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
		MaxAge:   -1,
	}
	if value != "" {
		c.Expires = issuedAt.Add(provider.LoginLifetime)
		c.MaxAge = int(provider.LoginLifetime.Seconds())
	}
	return c
}

// ReadMCPAuthorizeTx reads and validates a pending MCP authorization cookie.
// It reports whether the cookie was present so callers can clear invalid state.
func ReadMCPAuthorizeTx(r *http.Request, codec MCPAuthorizeCodec, now time.Time) (provider.MCPAuthorizeTx, bool, error) {
	cookie, err := r.Cookie(MCPAuthCookieName)
	if err != nil {
		if errors.Is(err, http.ErrNoCookie) {
			return provider.MCPAuthorizeTx{}, false, nil
		}
		return provider.MCPAuthorizeTx{}, true, err
	}
	if codec == nil || len(cookie.Value) > MaxCookieBytes {
		return provider.MCPAuthorizeTx{}, true, journal.ErrAuthRequired
	}
	tx, err := codec.DecodeMCPAuthorizeTx(cookie.Value)
	if err != nil || !tx.ValidAt(now) {
		return provider.MCPAuthorizeTx{}, true, journal.ErrAuthRequired
	}
	return tx, true, nil
}

// ClearMCPAuthorizeTx expires the pending MCP authorization cookie.
func ClearMCPAuthorizeTx(w http.ResponseWriter, secure bool) {
	http.SetCookie(w, MCPAuthCookie("", time.Time{}, secure))
}
