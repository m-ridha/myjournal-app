package session

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	provider "myjournal-app/internal/core/connection"
)

func TestMCPCodecPurposeIsolation(t *testing.T) {
	codec := NewCodec("synthetic-secret-key")
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	sess := provider.Session{
		Connection: provider.Connection{
			ProviderID:   "google",
			AccountID:    "acct-1",
			AccountEmail: "user@example.com",
			Credentials:  "refresh-token",
		},
		IssuedAt: now,
	}

	clientTok, err := codec.EncodeMCPClient(provider.MCPClient{
		ClientName:   "Test Agent",
		RedirectURIs: []string{"http://localhost:8080/cb"},
		IssuedAt:     now,
	})
	require.NoError(t, err)

	txTok, err := codec.EncodeMCPAuthorizeTx(provider.MCPAuthorizeTx{
		ClientID:      clientTok,
		RedirectURI:   "http://localhost:8080/cb",
		State:         "state-1",
		CodeChallenge: "challenge",
		Resource:      "https://myjournal.ink/mcp",
		Nonce:         "nonce-1",
		IssuedAt:      now,
	})
	require.NoError(t, err)

	codeTok, err := codec.EncodeMCPAuthCode(provider.MCPAuthCode{
		ID:            "jti-1",
		Session:       sess,
		ClientID:      clientTok,
		RedirectURI:   "http://localhost:8080/cb",
		CodeChallenge: "challenge",
		Resource:      "https://myjournal.ink/mcp",
		ExpiresAt:     now.Add(time.Minute),
	})
	require.NoError(t, err)

	accessTok, err := codec.EncodeMCPAccessToken(provider.MCPAccessToken{
		Session:   sess,
		ClientID:  clientTok,
		Resource:  "https://myjournal.ink/mcp",
		ExpiresAt: now.Add(time.Hour),
	})
	require.NoError(t, err)

	refreshTok, err := codec.EncodeMCPRefreshToken(provider.MCPRefreshToken{
		Session:    sess,
		ClientID:   clientTok,
		Resource:   "https://myjournal.ink/mcp",
		FamilyID:   "fam-1",
		Generation: 1,
	})
	require.NoError(t, err)

	// Browser session tokens must not decrypt under any MCP purpose and vice versa.
	sessionCookie, err := codec.Encode(sess)
	require.NoError(t, err)

	_, err = codec.Decode(accessTok)
	require.Error(t, err)
	_, err = codec.DecodeMCPAccessToken(sessionCookie)
	require.Error(t, err)
	_, err = codec.DecodeMCPAccessToken(refreshTok)
	require.Error(t, err)
	_, err = codec.DecodeMCPRefreshToken(accessTok)
	require.Error(t, err)
	_, err = codec.DecodeMCPAuthCode(txTok)
	require.Error(t, err)
	_, err = codec.DecodeMCPClient(accessTok)
	require.Error(t, err)

	gotAccess, err := codec.DecodeMCPAccessToken(accessTok)
	require.NoError(t, err)
	assert.Equal(t, sess.AccountID, gotAccess.Session.AccountID)
	assert.Equal(t, "https://myjournal.ink/mcp", gotAccess.Resource)

	gotCode, err := codec.DecodeMCPAuthCode(codeTok)
	require.NoError(t, err)
	assert.Equal(t, "jti-1", gotCode.ID)
}
