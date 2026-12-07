package web

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	provider "myjournal-app/internal/core/connection"
	"myjournal-app/internal/core/journal"
	"myjournal-app/internal/driver/web/authsession"
)

const (
	maxMCPAuthorizeQueryBytes = 8192
	maxMCPStateBytes          = 256
	maxMCPResourceBytes       = 320
	maxMCPActionBodyBytes     = 4096
)

func registerMCPAuthorizeRoutes(r chi.Router, cfg Options, mcpCodec authsession.MCPAuthorizeCodec, registry provider.Catalog, clk journal.Clock, renderer *Renderer) {
	base := strings.TrimRight(cfg.BaseURL, "/")
	expectedResource := base + "/mcp"

	r.Get("/oauth/authorize", handleMCPAuthorizeGet(cfg, mcpCodec, registry, clk, renderer, base, expectedResource))
	r.Post("/oauth/authorize", handleMCPAuthorizePost(cfg, mcpCodec, registry, clk, renderer, base, expectedResource))
}

func handleMCPAuthorizeGet(cfg Options, mcpCodec authsession.MCPAuthorizeCodec, registry provider.Catalog, clk journal.Clock, renderer *Renderer, base, expectedResource string) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Robots-Tag", "noindex")

		now := clk.Now()
		tx, client, fromQuery, err := resolveAuthorizeTx(req, mcpCodec, base, expectedResource, now)
		if err != nil {
			if !fromQuery {
				// Clear malformed or expired pending cookie when resuming without query params.
				if _, present, _ := authsession.ReadMCPAuthorizeTx(req, mcpCodec, now); present {
					authsession.ClearMCPAuthorizeTx(w, cfg.Session.CookieSecure)
				}
			}
			renderer.renderMCPError(w, http.StatusBadRequest)
			return
		}

		current, sessionErr := currentSession(req, cfg.Session.Codec, registry, now)
		if sessionErr != nil {
			if fromQuery && !writeMCPAuthorizeCookie(w, mcpCodec, tx, now, cfg.Session.CookieSecure) {
				renderer.renderMCPError(w, http.StatusBadRequest)
				return
			}
			renderer.renderMCPSignIn(w, http.StatusOK, registry, client, tx)
			return
		}

		scope := authsession.DraftScope(current)
		if fromQuery || tx.AccountScope != scope {
			if tx.AccountScope != "" && tx.AccountScope != scope {
				rotatedNonce, nonceErr := randomMCPToken()
				if nonceErr != nil {
					renderer.renderMCPError(w, http.StatusInternalServerError)
					return
				}
				tx.Nonce = rotatedNonce
			}
			tx.AccountScope = scope
			if !writeMCPAuthorizeCookie(w, mcpCodec, tx, now, cfg.Session.CookieSecure) {
				renderer.renderMCPError(w, http.StatusBadRequest)
				return
			}
		}

		allowRedirectFormAction(w, tx.RedirectURI)
		renderer.renderMCPConsent(w, current, client, tx)
	}
}

func handleMCPAuthorizePost(cfg Options, mcpCodec authsession.MCPAuthorizeCodec, registry provider.Catalog, clk journal.Clock, renderer *Renderer, base, expectedResource string) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Robots-Tag", "noindex")

		if mcpCodec == nil {
			renderer.renderMCPError(w, http.StatusInternalServerError)
			return
		}

		req.Body = http.MaxBytesReader(w, req.Body, maxMCPActionBodyBytes)
		if err := req.ParseForm(); err != nil {
			renderer.renderMCPError(w, http.StatusBadRequest)
			return
		}

		now := clk.Now()
		tx, present, err := authsession.ReadMCPAuthorizeTx(req, mcpCodec, now)
		if !present || err != nil {
			if present {
				authsession.ClearMCPAuthorizeTx(w, cfg.Session.CookieSecure)
			}
			renderer.renderMCPError(w, http.StatusBadRequest)
			return
		}

		client, err := validateAuthorizeTx(tx, mcpCodec, base, expectedResource, now)
		if err != nil {
			authsession.ClearMCPAuthorizeTx(w, cfg.Session.CookieSecure)
			renderer.renderMCPError(w, http.StatusBadRequest)
			return
		}

		submittedTx := req.PostForm["tx"]
		if len(submittedTx) != 1 || submittedTx[0] == "" || subtle.ConstantTimeCompare([]byte(submittedTx[0]), []byte(tx.Nonce)) != 1 {
			renderer.renderMCPError(w, http.StatusBadRequest)
			return
		}

		actions := req.PostForm["action"]
		if len(actions) != 1 || (actions[0] != "approve" && actions[0] != "deny") {
			renderer.renderMCPError(w, http.StatusBadRequest)
			return
		}

		if actions[0] == "deny" {
			authsession.ClearMCPAuthorizeTx(w, cfg.Session.CookieSecure)
			allowRedirectFormAction(w, tx.RedirectURI)
			redirectWithParams(w, req, tx.RedirectURI, map[string]string{
				"error": "access_denied",
				"state": tx.State,
			})
			return
		}

		current, sessionErr := currentSession(req, cfg.Session.Codec, registry, now)
		if sessionErr != nil {
			renderer.renderMCPSignIn(w, http.StatusUnauthorized, registry, client, tx)
			return
		}
		if tx.AccountScope == "" || subtle.ConstantTimeCompare([]byte(tx.AccountScope), []byte(authsession.DraftScope(current))) != 1 {
			renderer.renderMCPError(w, http.StatusBadRequest)
			return
		}

		jti, err := randomMCPToken()
		if err != nil {
			renderer.renderMCPError(w, http.StatusInternalServerError)
			return
		}

		code, err := mcpCodec.EncodeMCPAuthCode(provider.MCPAuthCode{
			ID:            jti,
			Session:       current,
			ClientID:      tx.ClientID,
			RedirectURI:   tx.RedirectURI,
			CodeChallenge: tx.CodeChallenge,
			Resource:      tx.Resource,
			ExpiresAt:     now.Add(provider.MCPAuthCodeLifetime),
		})
		if err != nil {
			renderer.renderMCPError(w, http.StatusInternalServerError)
			return
		}

		authsession.ClearMCPAuthorizeTx(w, cfg.Session.CookieSecure)
		allowRedirectFormAction(w, tx.RedirectURI)
		redirectWithParams(w, req, tx.RedirectURI, map[string]string{
			"code":  code,
			"state": tx.State,
		})
	}
}

var errInvalidMCPAuthorize = errors.New("invalid MCP authorize request")

func resolveAuthorizeTx(r *http.Request, mcpCodec authsession.MCPAuthorizeCodec, baseURL, expectedResource string, now time.Time) (provider.MCPAuthorizeTx, provider.MCPClient, bool, error) {
	if mcpCodec == nil || baseURL == "" {
		return provider.MCPAuthorizeTx{}, provider.MCPClient{}, r.URL.RawQuery != "", errInvalidMCPAuthorize
	}

	if r.URL.RawQuery != "" {
		if len(r.URL.RawQuery) > maxMCPAuthorizeQueryBytes {
			return provider.MCPAuthorizeTx{}, provider.MCPClient{}, true, errInvalidMCPAuthorize
		}
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			return provider.MCPAuthorizeTx{}, provider.MCPClient{}, true, errInvalidMCPAuthorize
		}

		clientID, ok := singleQueryParam(query, "client_id")
		redirectURI, okRedirect := singleQueryParam(query, "redirect_uri")
		responseType, okResp := singleQueryParam(query, "response_type")
		challengeMethod, okMethod := singleQueryParam(query, "code_challenge_method")
		codeChallenge, okChallenge := singleQueryParam(query, "code_challenge")
		state, okState := singleQueryParam(query, "state")
		resource, okResource := singleQueryParam(query, "resource")
		if !ok || !okRedirect || !okResp || !okMethod || !okChallenge || !okState || !okResource {
			return provider.MCPAuthorizeTx{}, provider.MCPClient{}, true, errInvalidMCPAuthorize
		}
		if responseType != "code" || challengeMethod != "S256" {
			return provider.MCPAuthorizeTx{}, provider.MCPClient{}, true, errInvalidMCPAuthorize
		}

		nonce, err := randomMCPToken()
		if err != nil {
			return provider.MCPAuthorizeTx{}, provider.MCPClient{}, true, err
		}

		tx := provider.MCPAuthorizeTx{
			ClientID:      clientID,
			RedirectURI:   redirectURI,
			State:         state,
			CodeChallenge: codeChallenge,
			Resource:      resource,
			Nonce:         nonce,
			IssuedAt:      now,
		}
		client, err := validateAuthorizeTx(tx, mcpCodec, baseURL, expectedResource, now)
		if err != nil {
			return provider.MCPAuthorizeTx{}, provider.MCPClient{}, true, err
		}
		return tx, client, true, nil
	}

	tx, present, err := authsession.ReadMCPAuthorizeTx(r, mcpCodec, now)
	if !present || err != nil {
		return provider.MCPAuthorizeTx{}, provider.MCPClient{}, false, errInvalidMCPAuthorize
	}
	client, err := validateAuthorizeTx(tx, mcpCodec, baseURL, expectedResource, now)
	if err != nil {
		return provider.MCPAuthorizeTx{}, provider.MCPClient{}, false, err
	}
	return tx, client, false, nil
}

func validateAuthorizeTx(tx provider.MCPAuthorizeTx, mcpCodec authsession.MCPAuthorizeCodec, baseURL, expectedResource string, now time.Time) (provider.MCPClient, error) {
	if baseURL == "" || !tx.ValidAt(now) {
		return provider.MCPClient{}, errInvalidMCPAuthorize
	}
	if len(tx.ClientID) == 0 || len(tx.ClientID) > provider.MaxMCPClientIDBytes {
		return provider.MCPClient{}, errInvalidMCPAuthorize
	}
	if len(tx.State) == 0 || len(tx.State) > maxMCPStateBytes || !utf8.ValidString(tx.State) || hasASCIIControl(tx.State) {
		return provider.MCPClient{}, errInvalidMCPAuthorize
	}
	if len(tx.Resource) == 0 || len(tx.Resource) > maxMCPResourceBytes || tx.Resource != expectedResource {
		return provider.MCPClient{}, errInvalidMCPAuthorize
	}
	if !provider.IsValidPKCEChallenge(tx.CodeChallenge) {
		return provider.MCPClient{}, errInvalidMCPAuthorize
	}
	if provider.ValidateRedirectURI(tx.RedirectURI) != nil {
		return provider.MCPClient{}, errInvalidMCPAuthorize
	}

	client, err := mcpCodec.DecodeMCPClient(tx.ClientID)
	if err != nil || !client.ValidAt(now) {
		return provider.MCPClient{}, errInvalidMCPAuthorize
	}
	if !slices.Contains(client.RedirectURIs, tx.RedirectURI) {
		return provider.MCPClient{}, errInvalidMCPAuthorize
	}
	return client, nil
}

func singleQueryParam(values url.Values, key string) (string, bool) {
	entries := values[key]
	if len(entries) != 1 || entries[0] == "" {
		return "", false
	}
	return entries[0], true
}

func redirectOrigin(rawURI string) string {
	parsed, err := url.Parse(rawURI)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return ""
	}
	return parsed.Scheme + "://" + parsed.Host
}

func allowRedirectFormAction(w http.ResponseWriter, rawRedirectURI string) {
	origin := redirectOrigin(rawRedirectURI)
	if origin == "" || strings.ContainsAny(origin, " \t\r\n;,") {
		return
	}
	csp := w.Header().Get("Content-Security-Policy")
	if csp == "" {
		return
	}
	w.Header().Set("Content-Security-Policy", strings.Replace(csp, "form-action 'self'", "form-action 'self' "+origin, 1))
}

func redirectWithParams(w http.ResponseWriter, r *http.Request, rawRedirectURI string, params map[string]string) {
	target, err := url.Parse(rawRedirectURI)
	if err != nil {
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	q := target.Query()
	for k, v := range params {
		q.Set(k, v)
	}
	target.RawQuery = q.Encode()
	http.Redirect(w, r, target.String(), http.StatusFound)
}

func (renderer *Renderer) mcpClientDisplayName(client provider.MCPClient) string {
	if client.ClientName != "" {
		return client.ClientName
	}
	return renderer.catalog.Text("oauthConsent.unnamedClient")
}

func (renderer *Renderer) renderMCPError(w http.ResponseWriter, status int) {
	renderer.renderPageStatus(w, status, pageData{
		TitleKey:       "oauthConsent.errorTitle",
		DescriptionKey: "oauthConsent.errorDescription",
		Page:           "oauth_consent",
		MCPError:       true,
	})
}

func (renderer *Renderer) renderMCPSignIn(w http.ResponseWriter, status int, registry provider.Catalog, client provider.MCPClient, tx provider.MCPAuthorizeTx) {
	_, googleLogin := registry.Lookup(provider.GoogleID)
	_, localLogin := registry.Lookup(provider.LocalID)
	renderer.renderPageStatus(w, status, pageData{
		TitleKey:        "oauthConsent.signInTitle",
		DescriptionKey:  "oauthConsent.signInDescription",
		Page:            "oauth_consent",
		SignedIn:        false,
		GoogleLogin:     googleLogin,
		LocalLogin:      localLogin,
		MCPClientName:   renderer.mcpClientDisplayName(client),
		MCPRedirectHost: redirectOrigin(tx.RedirectURI),
		MCPResource:     tx.Resource,
	})
}

func (renderer *Renderer) renderMCPConsent(w http.ResponseWriter, current provider.Session, client provider.MCPClient, tx provider.MCPAuthorizeTx) {
	accountName := current.AccountEmail
	if accountName == "" {
		accountName = current.AccountID
	}
	renderer.renderPage(w, pageData{
		TitleKey:          "oauthConsent.title",
		DescriptionKey:    "oauthConsent.description",
		Page:              "oauth_consent",
		SignedIn:          true,
		AccountName:       accountName,
		DraftScope:        authsession.DraftScope(current),
		MCPClientName:     renderer.mcpClientDisplayName(client),
		MCPRedirectHost:   redirectOrigin(tx.RedirectURI),
		MCPResource:       tx.Resource,
		MCPAuthorizeNonce: tx.Nonce,
	})
}

func writeMCPAuthorizeCookie(w http.ResponseWriter, mcpCodec authsession.MCPAuthorizeCodec, tx provider.MCPAuthorizeTx, now time.Time, secure bool) bool {
	encoded, err := mcpCodec.EncodeMCPAuthorizeTx(tx)
	if err != nil || len(encoded) > authsession.MaxEncodedBytes {
		return false
	}
	http.SetCookie(w, authsession.MCPAuthCookie(encoded, now, secure))
	return true
}

func randomMCPToken() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

func hasASCIIControl(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}
