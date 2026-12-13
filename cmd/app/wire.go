//go:build wireinject
// +build wireinject

package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"time"

	"github.com/google/wire"

	"myjournal-app/internal/config"
	provider "myjournal-app/internal/core/connection"
	"myjournal-app/internal/core/journal"
	"myjournal-app/internal/driven/cache/cachestore"
	cacheAdapter "myjournal-app/internal/driven/cache/local/bigcache"
	"myjournal-app/internal/driven/clock"
	googleProvider "myjournal-app/internal/driven/provider/google"
	localProvider "myjournal-app/internal/driven/provider/local"
	"myjournal-app/internal/driven/session"
	"myjournal-app/internal/driver/mcp"
	"myjournal-app/internal/driver/web"
	"myjournal-app/internal/driver/web/authsession"
	webHandler "myjournal-app/internal/driver/web/handler"
	webMiddleware "myjournal-app/internal/driver/web/middleware"
)

// App is the runtime composition built in the cmd/app layer.
type App struct {
	Server   *http.Server
	Logger   *slog.Logger
	Registry *provider.Registry
}

func BuildApp(cfg config.Config) (*App, func(), error) {
	panic(wire.Build(
		newLogger,
		newProviderRegistry,
		newClock,
		newJournalCache,
		newServiceFactory,
		newMCPServiceFactory,
		newRenderer,
		newWebOptions,
		newMCPOptions,
		newConnectionService,
		newSessionCodec,
		newReplayStore,
		newRefreshTracker,
		newIPLimiter,
		mcp.NewUserLimiter,
		newTopHandler,
		wire.Bind(new(provider.Catalog), new(*provider.Registry)),
		wire.Bind(new(webHandler.ConnectionService), new(*provider.Service)),
		wire.Bind(new(mcp.Codec), new(*session.Codec)),
		wire.Bind(new(mcp.ProviderValidator), new(*provider.Service)),
		wire.Bind(new(mcp.ReplayStore), new(*mcp.MemoryReplayStore)),
		wire.Bind(new(mcp.RefreshTracker), new(*mcp.MemoryRefreshTracker)),
		newHTTPServer,
		newApp,
	))
}

func newRenderer() (*web.Renderer, error) {
	return web.NewRendererWithVersion(version)
}

func newClock() journal.Clock {
	return clock.System{}
}

const (
	journalCacheTTL       = 2 * time.Minute
	httpReadHeaderTimeout = 5 * time.Second
	httpReadTimeout       = 15 * time.Second
	httpWriteTimeout      = 35 * time.Second
	httpIdleTimeout       = 60 * time.Second
	defaultLoopbackHost   = "127.0.0.1"
)

func newJournalCache() (*cachestore.Cache, func(), error) {
	storage, err := cacheAdapter.New(journalCacheTTL)
	if err != nil {
		return nil, nil, fmt.Errorf("initialize journal cache: %w", err)
	}
	cache, stopWarming := cachestore.NewWithWarming(storage, journalCacheTTL)
	return cache, func() { stopWarming(); _ = storage.Close() }, nil
}

func newServiceFactory(registry *provider.Registry, cache *cachestore.Cache, clk journal.Clock) webHandler.ServiceFactory {
	return func(ctx context.Context, current provider.Session) (webHandler.JournalService, error) {
		return buildJournalService(ctx, registry, cache, clk, current)
	}
}

func newMCPServiceFactory(registry *provider.Registry, cache *cachestore.Cache, clk journal.Clock) mcp.ServiceFactory {
	return func(ctx context.Context, current provider.Session) (mcp.JournalService, error) {
		return buildJournalService(ctx, registry, cache, clk, current)
	}
}

func buildJournalService(ctx context.Context, registry *provider.Registry, cache *cachestore.Cache, clk journal.Clock, current provider.Session) (*journal.Service, error) {
	p, ok := registry.Get(current.ProviderID)
	if !ok {
		return nil, fmt.Errorf("session provider is not configured")
	}
	store, err := p.Store(ctx, current.Connection)
	if err != nil {
		return nil, err
	}
	// The decorator checks the requesting store's authorization before sharing data.
	return journal.NewService(cache.WrapWithFactory(current.ProviderID+":"+current.AccountID, store, func(ctx context.Context) (journal.Store, error) {
		return p.Store(ctx, current.Connection)
	}), clk), nil
}

func newLogger(cfg config.Config) *slog.Logger {
	level := slog.LevelInfo
	switch cfg.LogLevel {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: level}))
	if version != "" {
		logger = logger.With("version", version)
	}
	return logger
}

func newProviderRegistry(cfg config.Config) (*provider.Registry, error) {
	if err := cfg.ValidateProviders(); err != nil {
		return nil, err
	}
	selected := cfg.ProviderIDs()
	providers := make([]provider.Provider, 0, len(selected))
	for _, name := range selected {
		switch name {
		case provider.LocalID:
			providers = append(providers, localProvider.New(cfg.BaseURL, cfg.LocalDataDir))
		case provider.GoogleID:
			googleProv, err := googleProvider.New(googleProvider.Config{
				ClientID:     cfg.GoogleClientID,
				ClientSecret: cfg.GoogleClientSecret,
				BaseURL:      cfg.BaseURL,
			})
			if err != nil {
				return nil, err
			}
			providers = append(providers, googleProv)
		}
	}
	return provider.NewRegistry(providers...), nil
}

func newHTTPServer(cfg config.Config, handler http.Handler) *http.Server {
	addr := fmt.Sprintf(":%d", cfg.Port)
	localEnabled := slices.Contains(cfg.ProviderIDs(), provider.LocalID)
	if localEnabled {
		// Loopback binding alone does not stop DNS rebinding to the local account.
		handler = webMiddleware.RequestAuthority(cfg.BaseURL)(handler)
	}
	if cfg.GoogleTestMode || localEnabled {
		host := defaultLoopbackHost
		origin, _ := url.Parse(cfg.BaseURL)
		if origin != nil {
			if ip := net.ParseIP(origin.Hostname()); ip != nil && ip.IsLoopback() {
				host = ip.String()
			}
		}
		addr = net.JoinHostPort(host, fmt.Sprint(cfg.Port))
	}
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ErrorLog:          log.New(serverLogWriter{}, "", 0),
		ReadHeaderTimeout: httpReadHeaderTimeout,
		ReadTimeout:       httpReadTimeout,
		WriteTimeout:      httpWriteTimeout,
		IdleTimeout:       httpIdleTimeout,
	}
}

func newApp(logger *slog.Logger, registry *provider.Registry, server *http.Server) *App {
	return &App{
		Server:   server,
		Logger:   logger,
		Registry: registry,
	}
}

func newConnectionService(registry *provider.Registry, clk journal.Clock) *provider.Service {
	return provider.NewService(registry, clk, rand.Reader)
}
func newWebOptions(cfg config.Config, codec *session.Codec) web.Options {
	return web.Options{
		BaseURL: cfg.BaseURL,
		Session: webHandler.Options{Codec: codec, MCPAuthorizeCodec: codec, CookieSecure: cfg.CookieSecure},
		HTTPS:   cfg.IsHTTPS(),
	}
}

func newMCPOptions(cfg config.Config) mcp.Options {
	return mcp.Options{
		BaseURL: cfg.BaseURL,
		HTTPS:   cfg.IsHTTPS(),
		Version: version,
	}
}

func newReplayStore() *mcp.MemoryReplayStore {
	return mcp.NewReplayStore()
}

func newRefreshTracker() *mcp.MemoryRefreshTracker {
	return mcp.NewRefreshTracker()
}

func newIPLimiter(cfg config.Config, clk journal.Clock) (*mcp.IPLimiter, error) {
	return mcp.NewIPLimiter(cfg.ProxyIPSource, clk)
}

func newTopHandler(
	webCfg web.Options,
	mcpCfg mcp.Options,
	registry provider.Catalog,
	clk journal.Clock,
	webFactory webHandler.ServiceFactory,
	mcpFactory mcp.ServiceFactory,
	renderer *web.Renderer,
	connections webHandler.ConnectionService,
	codec mcp.Codec,
	validator mcp.ProviderValidator,
	replay mcp.ReplayStore,
	refreshTracker mcp.RefreshTracker,
	ipLimiter *mcp.IPLimiter,
	userLimiter *mcp.UserLimiter,
) http.Handler {
	webHandler := web.NewRouter(webCfg, registry, clk, webFactory, renderer, connections)
	return mcp.NewRouter(mcpCfg, codec, registry, mcpFactory, validator, replay, refreshTracker, ipLimiter, userLimiter, clk, webHandler)
}

var (
	_ authsession.Codec             = (*session.Codec)(nil)
	_ authsession.MCPAuthorizeCodec = (*session.Codec)(nil)
	_ webHandler.ConnectionService  = (*provider.Service)(nil)
	_ mcp.Codec                     = (*session.Codec)(nil)
	_ mcp.ProviderValidator         = (*provider.Service)(nil)
)

func newSessionCodec(cfg config.Config) *session.Codec { return session.NewCodec(cfg.SessionKey) }
