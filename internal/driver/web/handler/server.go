package handler

import (
	"context"
	"errors"
	"net/http"
	"time"

	provider "myjournal-app/internal/core/connection"
	"myjournal-app/internal/core/journal"
	"myjournal-app/internal/driver/web/api"
	"myjournal-app/internal/driver/web/authsession"
	"myjournal-app/internal/driver/web/i18n"
)

// Options contains only browser-session transport configuration.
type Options struct {
	Codec             authsession.Codec
	MCPAuthorizeCodec authsession.MCPAuthorizeCodec
	CookieSecure      bool
}

// JournalService is the journal use-case contract consumed by HTTP handlers.
// Constructors in core continue to return their concrete implementation.
type JournalService interface {
	ListEntries(ctx context.Context, page, size int) (journal.ListPage, error)
	OpenFresh(ctx context.Context, d journal.Date) (journal.Entry, error)
	Open(ctx context.Context, d journal.Date) (journal.Entry, error)
	Save(ctx context.Context, d journal.Date, text string, base journal.Version) (journal.Entry, error)
	Delete(ctx context.Context, d journal.Date) error
	Month(ctx context.Context, year int, month time.Month) (journal.MonthView, error)
}

// ConnectionService is the connection use-case boundary consumed by HTTP delivery.
type ConnectionService interface {
	Begin(context.Context, provider.BeginInput) (provider.BeginResult, error)
	Complete(context.Context, provider.CompleteInput) (provider.Session, error)
	Disconnect(context.Context, provider.Session) error
	Settings(context.Context, provider.Session) (provider.Settings, error)
}

// ServiceFactory resolves a journal service for the validated browser session.
type ServiceFactory func(context.Context, provider.Session) (JournalService, error)

var ErrUnauthenticated = errors.New("authentication required")

// Server implements the generated OpenAPI chi server interface.
type Server struct {
	cfg            Options
	connections    ConnectionService
	registry       provider.Catalog
	serviceFactory ServiceFactory
	messages       i18n.Catalog
	now            func() time.Time
}

var _ api.ServerInterface = (*Server)(nil)

func New(cfg Options, registry provider.Catalog, service ServiceFactory, messages i18n.Catalog, clk journal.Clock, connections ConnectionService) *Server {
	return &Server{connections: connections, cfg: cfg, registry: registry, serviceFactory: service, messages: messages, now: clk.Now}
}

func (s *Server) message(key string) string { return s.messages.Text(key) }

func (s *Server) currentSession(r *http.Request) (provider.Session, error) {
	current, err := authsession.Read(r, s.cfg.Codec, s.registry, s.now())
	if err != nil {
		return provider.Session{}, err
	}
	if expected := r.Header.Get("X-Myjournal-Account"); expected != "" && expected != authsession.DraftScope(current) {
		return provider.Session{}, journal.ErrAuthRequired
	}
	return current, nil
}

func (s *Server) service(r *http.Request) (JournalService, error) {
	current, err := s.currentSession(r)
	if err != nil {
		return nil, err
	}
	return s.serviceFactory(r.Context(), current)
}

func (s *Server) writeServiceError(w http.ResponseWriter, err error) {
	status, code, key := http.StatusInternalServerError, api.ErrorCodeInternalError, i18n.KeyErrorInternal
	switch {
	case errors.Is(err, ErrUnauthenticated), errors.Is(err, journal.ErrAuthRequired):
		status, code, key = http.StatusUnauthorized, api.ErrorCodeUnauthorized, i18n.KeyErrorUnauthorized
	case errors.Is(err, journal.ErrUnavailable), errors.Is(err, context.DeadlineExceeded):
		status, code, key = http.StatusServiceUnavailable, api.ErrorCodeTemporarilyUnavailable, i18n.KeyErrorEntryUnavailable
	case errors.Is(err, journal.ErrNotFound):
		status, code, key = http.StatusNotFound, api.ErrorCodeNotFound, i18n.KeyErrorEntryUnavailable
	case errors.Is(err, journal.ErrConflict):
		status, code, key = http.StatusConflict, api.ErrorCodeConflict, i18n.KeyErrorConflict
	case errors.Is(err, journal.ErrFutureDate):
		status, code, key = http.StatusBadRequest, api.ErrorCodeFutureDate, i18n.KeyErrorFutureDate
	case errors.Is(err, journal.ErrInvalidDate):
		status, code, key = http.StatusBadRequest, api.ErrorCodeInvalidDate, i18n.KeyErrorInvalidDate
	case errors.Is(err, journal.ErrInvalidText):
		status, code, key = http.StatusBadRequest, api.ErrorCodeInvalidText, i18n.KeyErrorInvalidText
	case errors.Is(err, journal.ErrInvalidPagination):
		status, code, key = http.StatusBadRequest, api.ErrorCodeInvalidPagination, i18n.KeyErrorPagination
	}
	api.WriteError(w, status, code, s.message(key))
}
