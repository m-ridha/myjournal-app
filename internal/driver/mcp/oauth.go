package mcp

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"myjournal-app/internal/core/connection"
	"myjournal-app/internal/core/journal"
)

const maxOAuthBodyBytes = 16 << 10

const (
	errCodeCrossOriginForbidden   = "cross_origin_forbidden"
	errCodeInvalidClientMetadata  = "invalid_client_metadata"
	errCodeInvalidGrant           = "invalid_grant"
	errCodeInvalidRedirectURI     = "invalid_redirect_uri"
	errCodeInvalidRequest         = "invalid_request"
	errCodeInvalidTarget          = "invalid_target"
	errCodeMethodNotAllowed       = "method_not_allowed"
	errCodeRequestTooLarge        = "request_too_large"
	errCodeServerError            = "server_error"
	errCodeTemporarilyUnavailable = "temporarily_unavailable"
	errCodeUnauthorized           = "unauthorized"
	errCodeUnsupportedGrantType   = "unsupported_grant_type"
)

type oauthErrorResponse struct {
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description,omitempty"`
}

type protectedResourceMetadata struct {
	Resource               string   `json:"resource"`
	AuthorizationServers   []string `json:"authorization_servers"`
	BearerMethodsSupported []string `json:"bearer_methods_supported"`
}

type authorizationServerMetadata struct {
	Issuer                            string   `json:"issuer"`
	AuthorizationEndpoint             string   `json:"authorization_endpoint"`
	TokenEndpoint                     string   `json:"token_endpoint"`
	RegistrationEndpoint              string   `json:"registration_endpoint"`
	ResponseTypesSupported            []string `json:"response_types_supported"`
	GrantTypesSupported               []string `json:"grant_types_supported"`
	TokenEndpointAuthMethodsSupported []string `json:"token_endpoint_auth_methods_supported"`
	CodeChallengeMethodsSupported     []string `json:"code_challenge_methods_supported"`
}

type clientRegistrationRequest struct {
	ClientName              string   `json:"client_name"`
	RedirectURIs            []string `json:"redirect_uris"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	TokenEndpointAuthMethod *string  `json:"token_endpoint_auth_method"`
}

type clientRegistrationResponse struct {
	ClientID                string   `json:"client_id"`
	ClientName              string   `json:"client_name,omitempty"`
	RedirectURIs            []string `json:"redirect_uris"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	ClientIDIssuedAt        int64    `json:"client_id_issued_at"`
}

type tokenSuccessResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
}

// OAuthHandler serves RFC 9728/8414 metadata, stateless Dynamic Client Registration,
// and OAuth 2.1 authorization_code / refresh_token exchanges.
type OAuthHandler struct {
	baseURL        string
	resourceURL    string
	codec          Codec
	replay         ReplayStore
	refreshTracker RefreshTracker
	validator      ProviderValidator
	now            func() time.Time
}

// NewOAuthHandler constructs the OAuth 2.1 endpoint handler using the startup APP_BASE_URL.
func NewOAuthHandler(baseURL string, codec Codec, replay ReplayStore, refreshTracker RefreshTracker, validator ProviderValidator, clk journal.Clock) *OAuthHandler {
	normalized := strings.TrimRight(baseURL, "/")
	now := time.Now
	if clk != nil {
		now = clk.Now
	}
	return &OAuthHandler{
		baseURL:        normalized,
		resourceURL:    normalized + "/mcp",
		codec:          codec,
		replay:         replay,
		refreshTracker: refreshTracker,
		validator:      validator,
		now:            now,
	}
}

// ProtectedResourceMetadata serves RFC 9728 OAuth protected resource metadata derived strictly from APP_BASE_URL.
func (h *OAuthHandler) ProtectedResourceMetadata(w http.ResponseWriter, _ *http.Request) {
	writeOAuthJSON(w, http.StatusOK, protectedResourceMetadata{
		Resource:               h.resourceURL,
		AuthorizationServers:   []string{h.baseURL},
		BearerMethodsSupported: []string{"header"},
	})
}

// AuthorizationServerMetadata serves RFC 8414 OAuth authorization server metadata derived strictly from APP_BASE_URL.
func (h *OAuthHandler) AuthorizationServerMetadata(w http.ResponseWriter, _ *http.Request) {
	writeOAuthJSON(w, http.StatusOK, authorizationServerMetadata{
		Issuer:                            h.baseURL,
		AuthorizationEndpoint:             h.baseURL + "/oauth/authorize",
		TokenEndpoint:                     h.baseURL + "/oauth/token",
		RegistrationEndpoint:              h.baseURL + "/oauth/register",
		ResponseTypesSupported:            []string{"code"},
		GrantTypesSupported:               []string{"authorization_code", "refresh_token"},
		TokenEndpointAuthMethodsSupported: []string{"none"},
		CodeChallengeMethodsSupported:     []string{"S256"},
	})
}

// RegisterClient implements stateless RFC 7591 Dynamic Client Registration for public PKCE clients.
func (h *OAuthHandler) RegisterClient(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)

	payload, ok := readBoundedBody(w, r, maxOAuthBodyBytes, errCodeInvalidClientMetadata)
	if !ok {
		return
	}
	if !utf8.Valid(payload) || CheckUnpairedJSONSurrogates(payload) != nil {
		writeOAuthError(w, http.StatusBadRequest, errCodeInvalidClientMetadata, "request body must be valid UTF-8 JSON")
		return
	}

	var req clientRegistrationRequest
	if err := decodeSingleJSON(payload, &req); err != nil {
		writeOAuthError(w, http.StatusBadRequest, errCodeInvalidClientMetadata, "invalid client registration JSON")
		return
	}

	if req.TokenEndpointAuthMethod != nil && *req.TokenEndpointAuthMethod != "none" {
		writeOAuthError(w, http.StatusBadRequest, errCodeInvalidClientMetadata, "token_endpoint_auth_method must be none")
		return
	}

	grantTypes, ok := validateRegistrationGrants(req.GrantTypes)
	if !ok {
		writeOAuthError(w, http.StatusBadRequest, errCodeInvalidClientMetadata, "unsupported grant_types")
		return
	}

	responseTypes, ok := validateRegistrationResponseTypes(req.ResponseTypes)
	if !ok {
		writeOAuthError(w, http.StatusBadRequest, errCodeInvalidClientMetadata, "unsupported response_types")
		return
	}

	if !utf8.ValidString(req.ClientName) {
		writeOAuthError(w, http.StatusBadRequest, errCodeInvalidClientMetadata, "invalid client_name")
		return
	}
	if err := connection.ValidateClientRegistration(req.ClientName, req.RedirectURIs); err != nil {
		code := errCodeInvalidClientMetadata
		if errors.Is(err, connection.ErrInvalidMCPRedirectURI) {
			code = errCodeInvalidRedirectURI
		}
		writeOAuthError(w, http.StatusBadRequest, code, err.Error())
		return
	}

	now := h.now().UTC()
	redirectURIs := append([]string(nil), req.RedirectURIs...)
	clientID, err := h.codec.EncodeMCPClient(connection.MCPClient{
		ClientName:   req.ClientName,
		RedirectURIs: redirectURIs,
		IssuedAt:     now,
	})
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, errCodeServerError, "unable to register client")
		return
	}
	if len(clientID) > connection.MaxMCPClientIDBytes {
		writeOAuthError(w, http.StatusBadRequest, errCodeInvalidClientMetadata, "client registration exceeds maximum size")
		return
	}

	writeOAuthJSON(w, http.StatusCreated, clientRegistrationResponse{
		ClientID:                clientID,
		ClientName:              req.ClientName,
		RedirectURIs:            redirectURIs,
		GrantTypes:              grantTypes,
		ResponseTypes:           responseTypes,
		TokenEndpointAuthMethod: "none",
		ClientIDIssuedAt:        now.Unix(),
	})
}

// ExchangeToken implements POST /oauth/token for authorization_code (with PKCE S256) and refresh_token grants.
func (h *OAuthHandler) ExchangeToken(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)

	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/x-www-form-urlencoded" {
		writeOAuthError(w, http.StatusBadRequest, errCodeInvalidRequest, "Content-Type must be application/x-www-form-urlencoded")
		return
	}

	body, ok := readBoundedBody(w, r, maxOAuthBodyBytes, errCodeInvalidRequest)
	if !ok {
		return
	}

	form, err := url.ParseQuery(string(body))
	if err != nil {
		writeOAuthError(w, http.StatusBadRequest, errCodeInvalidRequest, "malformed form body")
		return
	}

	if hasDuplicateTokenParams(form) {
		writeOAuthError(w, http.StatusBadRequest, errCodeInvalidRequest, "duplicate token parameters")
		return
	}

	switch form.Get("grant_type") {
	case "":
		writeOAuthError(w, http.StatusBadRequest, errCodeInvalidRequest, "grant_type is required")
	case "authorization_code":
		h.exchangeAuthorizationCode(w, form)
	case "refresh_token":
		h.exchangeRefreshToken(w, r.Context(), form)
	default:
		writeOAuthError(w, http.StatusBadRequest, errCodeUnsupportedGrantType, "grant_type is not supported")
	}
}

func (h *OAuthHandler) exchangeAuthorizationCode(w http.ResponseWriter, form url.Values) {
	rawCode := form.Get("code")
	redirectURI := form.Get("redirect_uri")
	clientID := form.Get("client_id")
	codeVerifier := form.Get("code_verifier")

	if rawCode == "" || redirectURI == "" || clientID == "" || codeVerifier == "" {
		writeOAuthError(w, http.StatusBadRequest, errCodeInvalidRequest, "code, redirect_uri, client_id, and code_verifier are required")
		return
	}

	if form.Has("resource") && form.Get("resource") != h.resourceURL {
		writeOAuthError(w, http.StatusBadRequest, errCodeInvalidTarget, "resource does not match server")
		return
	}

	now := h.now()
	authCode, err := h.codec.DecodeMCPAuthCode(rawCode)
	if err != nil || !authCode.ValidAt(now) {
		writeOAuthError(w, http.StatusBadRequest, errCodeInvalidGrant, "invalid or expired authorization code")
		return
	}

	if subtle.ConstantTimeCompare([]byte(clientID), []byte(authCode.ClientID)) != 1 ||
		redirectURI != authCode.RedirectURI ||
		authCode.Resource != h.resourceURL {
		writeOAuthError(w, http.StatusBadRequest, errCodeInvalidGrant, "authorization code binding mismatch")
		return
	}

	if !connection.VerifyPKCES256(codeVerifier, authCode.CodeChallenge) {
		writeOAuthError(w, http.StatusBadRequest, errCodeInvalidGrant, "PKCE verification failed")
		return
	}

	if err := h.replay.Consume(authCode.ID, authCode.ExpiresAt, now); err != nil {
		if errors.Is(err, ErrReplayCapacity) {
			writeOAuthError(w, http.StatusServiceUnavailable, errCodeTemporarilyUnavailable, "authorization code store at capacity")
			return
		}
		writeOAuthError(w, http.StatusBadRequest, errCodeInvalidGrant, "authorization code already used")
		return
	}

	familyID, err := randomTokenFamilyID()
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, errCodeServerError, "unable to issue refresh family")
		return
	}

	h.issueTokenPair(w, authCode.Session, authCode.ClientID, authCode.Resource, familyID, 1, now)
}

func (h *OAuthHandler) exchangeRefreshToken(w http.ResponseWriter, ctx context.Context, form url.Values) {
	rawRefresh := form.Get("refresh_token")
	if rawRefresh == "" {
		writeOAuthError(w, http.StatusBadRequest, errCodeInvalidRequest, "refresh_token is required")
		return
	}

	if form.Has("resource") && form.Get("resource") != h.resourceURL {
		writeOAuthError(w, http.StatusBadRequest, errCodeInvalidTarget, "resource does not match server")
		return
	}

	now := h.now()
	refresh, err := h.codec.DecodeMCPRefreshToken(rawRefresh)
	if err != nil || !refresh.ValidAt(now) || refresh.Resource != h.resourceURL {
		writeOAuthError(w, http.StatusBadRequest, errCodeInvalidGrant, "invalid or expired refresh token")
		return
	}

	if form.Has("client_id") {
		clientID := form.Get("client_id")
		if clientID == "" || subtle.ConstantTimeCompare([]byte(clientID), []byte(refresh.ClientID)) != 1 {
			writeOAuthError(w, http.StatusBadRequest, errCodeInvalidGrant, "client_id mismatch")
			return
		}
	}

	if h.validator == nil {
		writeOAuthError(w, http.StatusInternalServerError, errCodeServerError, "provider validator unavailable")
		return
	}
	if h.refreshTracker == nil {
		writeOAuthError(w, http.StatusInternalServerError, errCodeServerError, "refresh token tracker unavailable")
		return
	}

	if err := h.refreshTracker.CheckReplay(refresh.FamilyID, refresh.Generation, now); err != nil {
		writeOAuthError(w, http.StatusBadRequest, errCodeInvalidGrant, "refresh token already used or revoked")
		return
	}

	if err := h.validator.ValidateRefreshGrant(ctx, refresh.Session); err != nil {
		if errors.Is(err, journal.ErrUnavailable) || errors.Is(err, context.DeadlineExceeded) {
			writeOAuthError(w, http.StatusServiceUnavailable, errCodeTemporarilyUnavailable, "provider temporarily unavailable")
			return
		}
		writeOAuthError(w, http.StatusBadRequest, errCodeInvalidGrant, "provider authorization revoked")
		return
	}

	if err := h.refreshTracker.Use(refresh.FamilyID, refresh.Generation, connection.BoundRefreshExpiry(refresh.Session.IssuedAt), now); err != nil {
		if errors.Is(err, ErrReplayCapacity) {
			writeOAuthError(w, http.StatusServiceUnavailable, errCodeTemporarilyUnavailable, "refresh token tracker at capacity")
			return
		}
		writeOAuthError(w, http.StatusBadRequest, errCodeInvalidGrant, "refresh token already used or revoked")
		return
	}

	h.issueTokenPair(w, refresh.Session, refresh.ClientID, refresh.Resource, refresh.FamilyID, refresh.Generation+1, now)
}

func (h *OAuthHandler) issueTokenPair(w http.ResponseWriter, session connection.Session, clientID, resource, familyID string, generation int, now time.Time) {
	accessExpiry := connection.BoundAccessExpiry(session.IssuedAt, now)
	if !accessExpiry.After(now) {
		writeOAuthError(w, http.StatusBadRequest, errCodeInvalidGrant, "session has expired")
		return
	}

	accessToken, err := h.codec.EncodeMCPAccessToken(connection.MCPAccessToken{
		Session:   session,
		ClientID:  clientID,
		Resource:  resource,
		ExpiresAt: accessExpiry,
	})
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, errCodeServerError, "unable to issue access token")
		return
	}

	refreshToken, err := h.codec.EncodeMCPRefreshToken(connection.MCPRefreshToken{
		Session:    session,
		ClientID:   clientID,
		Resource:   resource,
		FamilyID:   familyID,
		Generation: generation,
	})
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, errCodeServerError, "unable to issue refresh token")
		return
	}

	expiresIn := int64(accessExpiry.Sub(now).Seconds())
	if expiresIn < 1 {
		expiresIn = 1
	}

	writeOAuthJSON(w, http.StatusOK, tokenSuccessResponse{
		AccessToken:  accessToken,
		TokenType:    "Bearer",
		ExpiresIn:    expiresIn,
		RefreshToken: refreshToken,
	})
}

func randomTokenFamilyID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

func validateRegistrationGrants(grants []string) ([]string, bool) {
	if grants == nil {
		return []string{"authorization_code", "refresh_token"}, true
	}
	if len(grants) == 0 || !slices.Contains(grants, "authorization_code") {
		return nil, false
	}
	for _, grant := range grants {
		switch grant {
		case "authorization_code", "refresh_token":
		default:
			return nil, false
		}
	}
	return append([]string(nil), grants...), true
}

func validateRegistrationResponseTypes(types []string) ([]string, bool) {
	if types == nil {
		return []string{"code"}, true
	}
	if len(types) == 0 {
		return nil, false
	}
	for _, rt := range types {
		if rt != "code" {
			return nil, false
		}
	}
	return append([]string(nil), types...), true
}

func readBoundedBody(w http.ResponseWriter, r *http.Request, limit int64, oauthErr string) ([]byte, bool) {
	payload, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeOAuthError(w, http.StatusRequestEntityTooLarge, oauthErr, "request body too large")
		} else {
			writeOAuthError(w, http.StatusBadRequest, oauthErr, "unable to read request body")
		}
		return nil, false
	}
	return payload, true
}

func decodeSingleJSON(payload []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(payload))
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("unexpected trailing JSON data")
	}
	return nil
}

func hasDuplicateTokenParams(form url.Values) bool {
	for _, key := range []string{"grant_type", "code", "redirect_uri", "client_id", "code_verifier", "refresh_token", "resource"} {
		if len(form[key]) > 1 {
			return true
		}
	}
	return false
}

func setNoStoreHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
}

func writeOAuthJSON(w http.ResponseWriter, status int, payload any) {
	setNoStoreHeaders(w)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeOAuthError(w http.ResponseWriter, status int, code, description string) {
	writeOAuthJSON(w, status, oauthErrorResponse{
		Error:            code,
		ErrorDescription: description,
	})
}
