package connection

import (
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateRedirectURI(t *testing.T) {
	valid := []string{
		"https://claude.ai/api/mcp/auth_callback",
		"http://localhost:8080/callback",
		"http://127.0.0.1:5173/oauth/callback",
		"http://[::1]:4321/cb",
		"http://localhost/callback",
	}
	for _, raw := range valid {
		require.NoError(t, ValidateRedirectURI(raw), raw)
	}

	invalid := []string{
		"",
		"javascript:alert(1)",
		"http://example.com/cb",
		"https://127.0.0.1/cb",
		"https://93.184.216.34/cb",
		"https://[fe80::1%25eth0]/cb",
		"https://user:pass@claude.ai/cb",
		"https://claude.ai/cb#fragment",
		`https://claude.ai/cb?a="b"`,
		`https://claude.ai/cb?a=\b`,
		"https://claude.ai/cb?a=\u2028b",
		"https://claude.ai/" + strings.Repeat("a", MaxMCPRedirectURIBytes),
		"http://127.0.0.2.evil.com/cb",
	}
	for _, raw := range invalid {
		require.Error(t, ValidateRedirectURI(raw), raw)
	}
}

func TestVerifyPKCES256(t *testing.T) {
	verifier := strings.Repeat("a", 43)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	assert.True(t, IsValidPKCEChallenge(challenge))
	assert.True(t, VerifyPKCES256(verifier, challenge))
	assert.False(t, VerifyPKCES256(verifier, strings.Repeat("b", 43)))
	assert.False(t, VerifyPKCES256("short", challenge))
	assert.False(t, VerifyPKCES256(strings.Repeat("a", 42)+"!", challenge))
	assert.False(t, IsValidPKCEChallenge("not-valid-challenge"))
}

func TestMCPTokenLifetimesCapAtSessionExpiry(t *testing.T) {
	issuedAt := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	now := issuedAt.Add(30*24*time.Hour - 15*time.Minute)

	accessExpiry := BoundAccessExpiry(issuedAt, now)
	assert.Equal(t, issuedAt.Add(Lifetime), accessExpiry)
	assert.Equal(t, issuedAt.Add(Lifetime), BoundRefreshExpiry(issuedAt))

	early := issuedAt.Add(10 * time.Minute)
	assert.Equal(t, early.Add(MCPAccessTokenLifetime), BoundAccessExpiry(issuedAt, early))
}

func TestMCPTokenValidationRequiresNonceAndFamily(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	tx := MCPAuthorizeTx{
		ClientID:      "client-1",
		RedirectURI:   "https://claude.ai/api/mcp/auth_callback",
		CodeChallenge: strings.Repeat("a", 43),
		IssuedAt:      now,
	}
	assert.False(t, tx.ValidAt(now))
	tx.Nonce = "nonce-1"
	assert.True(t, tx.ValidAt(now))

	session := Session{
		Connection: Connection{ProviderID: "google", AccountID: "acct-1"},
		IssuedAt:   now,
	}
	refresh := MCPRefreshToken{
		Session:  session,
		ClientID: "client-1",
	}
	assert.False(t, refresh.ValidAt(now))
	refresh.FamilyID = "fam-1"
	refresh.Generation = 0
	assert.False(t, refresh.ValidAt(now))
	refresh.Generation = 1
	assert.True(t, refresh.ValidAt(now))
}
