// Package mcp implements the remote stateless Streamable HTTP MCP server,
// OAuth 2.1 discovery/registration/token endpoints, and bounded protections.
package mcp

import (
	"context"
	"time"

	"myjournal-app/internal/core/connection"
	"myjournal-app/internal/core/journal"
)

// Codec seals and verifies purpose-bound MCP OAuth and registration credentials.
type Codec interface {
	EncodeMCPClient(connection.MCPClient) (string, error)
	DecodeMCPClient(string) (connection.MCPClient, error)
	EncodeMCPAuthCode(connection.MCPAuthCode) (string, error)
	DecodeMCPAuthCode(string) (connection.MCPAuthCode, error)
	EncodeMCPAccessToken(connection.MCPAccessToken) (string, error)
	DecodeMCPAccessToken(string) (connection.MCPAccessToken, error)
	EncodeMCPRefreshToken(connection.MCPRefreshToken) (string, error)
	DecodeMCPRefreshToken(string) (connection.MCPRefreshToken, error)
}

// JournalService is the journal use-case contract consumed by MCP tool handlers.
type JournalService interface {
	ListEntries(ctx context.Context, page, size int) (journal.ListPage, error)
	OpenFresh(ctx context.Context, d journal.Date) (journal.Entry, error)
	Open(ctx context.Context, d journal.Date) (journal.Entry, error)
	Save(ctx context.Context, d journal.Date, text string, base journal.Version) (journal.Entry, error)
	Delete(ctx context.Context, d journal.Date) error
	Month(ctx context.Context, year int, month time.Month) (journal.MonthView, error)
}

// ServiceFactory resolves a journal service for an authenticated MCP session.
type ServiceFactory func(context.Context, connection.Session) (JournalService, error)

// ProviderValidator verifies that an underlying provider grant remains active
// when exchanging an OAuth refresh token.
type ProviderValidator interface {
	ValidateRefreshGrant(ctx context.Context, session connection.Session) error
}

// ReplayStore enforces single-use consumption of authorization code identifiers.
type ReplayStore interface {
	Consume(id string, expiresAt time.Time, now time.Time) error
}

// RefreshTracker enforces single-use rotation and family revocation for MCP refresh tokens.
type RefreshTracker interface {
	CheckReplay(familyID string, generation int, now time.Time) error
	Use(familyID string, generation int, expiresAt time.Time, now time.Time) error
}

type storeAuthorizer interface {
	Authorize(context.Context) error
}

// RegistryValidator checks provider registration and underlying store authorization
// on refresh_token grants without performing journal content reads.
type RegistryValidator struct {
	registry *connection.Registry
}

var _ ProviderValidator = (*RegistryValidator)(nil)

// NewProviderValidator constructs a ProviderValidator backed by the configured provider registry.
func NewProviderValidator(registry *connection.Registry) *RegistryValidator {
	return &RegistryValidator{registry: registry}
}

// ValidateRefreshGrant ensures the session's provider is active and its underlying grant is unrevoked.
func (v *RegistryValidator) ValidateRefreshGrant(ctx context.Context, session connection.Session) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if v == nil || v.registry == nil {
		return journal.ErrAuthRequired
	}
	provider, ok := v.registry.Get(session.ProviderID)
	if !ok {
		return journal.ErrAuthRequired
	}
	store, err := provider.Store(ctx, session.Connection)
	if err != nil {
		return err
	}
	if authorizer, ok := store.(storeAuthorizer); ok {
		return authorizer.Authorize(ctx)
	}
	return nil
}
