package mcp

import (
	"context"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"myjournal-app/internal/core/connection"
	"myjournal-app/internal/core/journal"
	webMiddleware "myjournal-app/internal/driver/web/middleware"
)

const requestTimeout = 30 * time.Second

// Options configures the top-level MCP HTTP router.
type Options struct {
	BaseURL string
	HTTPS   bool
	Version string
}

// NewRouter mounts stateless OAuth 2.1 discovery/registration/token endpoints and /mcp
// ahead of webHandler, applying pre-auth IP rate limiting across /oauth/* (including
// /oauth/authorize before delegating to webHandler) and delegating all other routes.
func NewRouter(
	cfg Options,
	codec Codec,
	catalog connection.Catalog,
	serviceFactory ServiceFactory,
	validator ProviderValidator,
	replay ReplayStore,
	refreshTracker RefreshTracker,
	ipLimiter *IPLimiter,
	userLimiter *UserLimiter,
	clk journal.Clock,
	webHandler http.Handler,
) http.Handler {
	oauthHandler := NewOAuthHandler(cfg.BaseURL, codec, replay, refreshTracker, validator, clk)
	mcpServer := NewServer(cfg.BaseURL, cfg.Version, codec, catalog, serviceFactory, userLimiter, clk)

	r := chi.NewRouter()

	r.Route("/.well-known", func(wk chi.Router) {
		wk.Group(func(machine chi.Router) {
			applyMCPMiddleware(machine, cfg.HTTPS)
			machine.Get("/oauth-protected-resource", oauthHandler.ProtectedResourceMetadata)
			machine.Get("/oauth-protected-resource/mcp", oauthHandler.ProtectedResourceMetadata)
			machine.Get("/oauth-authorization-server", oauthHandler.AuthorizationServerMetadata)
		})
		wk.MethodNotAllowed(machineMethodNotAllowedHandler(r, func(sub chi.Router) {
			applyMCPMiddleware(sub, cfg.HTTPS)
		}))
		wk.NotFound(delegateHandler(webHandler))
	})

	r.Route("/oauth", func(oa chi.Router) {
		applyMCPSecurityHeaders(oa, cfg.HTTPS)
		if ipLimiter != nil {
			oa.Use(ipLimiter.Middleware)
		}
		oa.Group(func(machine chi.Router) {
			applyMCPRequestPipeline(machine)
			machine.Post("/register", oauthHandler.RegisterClient)
			machine.Post("/token", oauthHandler.ExchangeToken)
		})
		oa.MethodNotAllowed(machineMethodNotAllowedHandler(r, applyMCPRequestPipeline))
		oa.NotFound(delegateHandler(webHandler))
	})

	r.Group(func(mcpGroup chi.Router) {
		applyMCPMiddleware(mcpGroup, cfg.HTTPS)
		mcpGroup.Handle("/mcp", mcpServer)
	})

	r.NotFound(delegateHandler(webHandler))
	r.MethodNotAllowed(delegateHandler(webHandler))

	return r
}

func applyMCPMiddleware(r chi.Router, https bool) {
	applyMCPSecurityHeaders(r, https)
	applyMCPRequestPipeline(r)
}

func applyMCPSecurityHeaders(r chi.Router, https bool) {
	r.Use(webMiddleware.SecurityHeaders)
	r.Use(noindexHeaders)
	if https {
		r.Use(webMiddleware.StrictTransportSecurity)
	}
}

func applyMCPRequestPipeline(r chi.Router) {
	r.Use(middleware.RequestID)
	r.Use(webMiddleware.RequestLog)
	r.Use(webMiddleware.Recoverer(func(w http.ResponseWriter, _ *http.Request) {
		writeOAuthError(w, http.StatusInternalServerError, errCodeServerError, errDescServerError)
	}))
	r.Use(middleware.Timeout(requestTimeout))
}

func noindexHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Robots-Tag", "noindex")
		next.ServeHTTP(w, r)
	})
}

func machineMethodNotAllowedHandler(root chi.Router, applyMiddleware func(chi.Router)) http.HandlerFunc {
	sub := chi.NewRouter()
	applyMiddleware(sub)
	sub.Handle("/*", methodNotAllowedHandler(root))
	return sub.ServeHTTP
}

func methodNotAllowedHandler(router chi.Router) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		for _, method := range []string{
			http.MethodConnect,
			http.MethodDelete,
			http.MethodGet,
			http.MethodHead,
			http.MethodOptions,
			http.MethodPatch,
			http.MethodPost,
			http.MethodPut,
			http.MethodTrace,
		} {
			if router.Match(chi.NewRouteContext(), method, req.URL.Path) {
				w.Header().Add("Allow", method)
			}
		}
		writeOAuthError(w, http.StatusMethodNotAllowed, errCodeMethodNotAllowed, errDescMethodNotAllowed)
	}
}

func delegateHandler(webHandler http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if webHandler == nil {
			http.NotFound(w, r)
			return
		}
		// Reset parent chi RouteContext so delegated chi subrouters resolve full URL paths.
		clean := r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, nil))
		webHandler.ServeHTTP(w, clean)
	}
}
