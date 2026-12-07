package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"
	"github.com/stretchr/testify/require"

	"myjournal-app/internal/config"
	provider "myjournal-app/internal/core/connection"
	"myjournal-app/internal/core/journal"
	"myjournal-app/internal/driven/clock"
	"myjournal-app/internal/driven/provider/local"
	"myjournal-app/internal/driver/web/api"
	"myjournal-app/internal/driver/web/i18n"
	"myjournal-app/internal/testutil"
)

func assertJSONError(t *testing.T, res *httptest.ResponseRecorder, status int, code api.ErrorCode, description string) {
	t.Helper()
	if res.Code != status || res.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("status=%d content-type=%q body=%s", res.Code, res.Header().Get("Content-Type"), res.Body.String())
	}
	var body api.Error
	if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil || body.Error != code || !body.Error.Valid() || body.ErrorDescription != description {
		t.Fatalf("error body=%s err=%v", res.Body.String(), err)
	}
}

func TestSaveRequiredFieldsPreserveExistingEntry(t *testing.T) {
	registry := provider.NewRegistry(local.New(testutil.LocalBaseURL, t.TempDir()))
	h := newTestServer(config.Config{SessionKey: "test-key"}, registry, localServiceFactory(registry), testCatalog(t), clock.System{})
	date := openapi_types.Date{Time: time.Date(2026, 9, 21, 0, 0, 0, 0, time.UTC)}
	save := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPut, "/api/v1/entries/2026-09-21", strings.NewReader(body))
		addLocalSession(t, r)
		w := httptest.NewRecorder()
		h.SaveEntry(w, r, date)
		return w
	}
	first := save(`{"text":"original","base_version":""}`)
	var entry api.Entry
	if first.Code != 200 {
		t.Fatal(first.Body.String())
	}
	err := json.Unmarshal(first.Body.Bytes(), &entry)
	require.NoError(t, err)
	for _, body := range []string{
		`null`,
		`{}`,
		`{"text":"replacement"}`,
		fmt.Sprintf(`{"text":"replacement","baseVersion":%q}`, entry.Version),
		fmt.Sprintf(`{"text":null,"base_version":%q}`, entry.Version),
		fmt.Sprintf(`{"base_version":%q}`, entry.Version),
		`{"text":"replacement","base_version":null}`,
		`{"text":42,"base_version":""}`,
	} {
		t.Run(body, func(t *testing.T) {
			assertJSONError(t, save(body), 400, api.ErrorCodeInvalidRequest, testCatalog(t).Text(i18n.KeyErrorInvalidRequest))
		})
	}
	r := httptest.NewRequest(http.MethodGet, "/api/v1/entries/2026-09-21", nil)
	addLocalSession(t, r)
	w := httptest.NewRecorder()
	h.GetEntry(w, r, date)
	var loaded api.Entry
	err = json.Unmarshal(w.Body.Bytes(), &loaded)
	require.NoError(t, err)
	if loaded.Text != entry.Text || loaded.Version != entry.Version {
		t.Fatal("invalid request changed saved entry")
	}
	assertJSONError(t, save(`{"text":"stale","base_version":""}`), 409, api.ErrorCodeConflict, testCatalog(t).Text(i18n.KeyErrorConflict))
	updated := save(fmt.Sprintf(`{"text":"","base_version":%q}`, entry.Version))
	if updated.Code != 200 {
		t.Fatalf("explicit empty text rejected: %s", updated.Body.String())
	}
}

func TestCalendarRejectsInvalidMonth(t *testing.T) {
	registry := provider.NewRegistry(local.New(testutil.LocalBaseURL, t.TempDir()))
	h := newTestServer(config.Config{SessionKey: "test-key"}, registry, localServiceFactory(registry), testCatalog(t), clock.System{})
	for _, month := range []string{"", "2026-13", "2026-00", "2026-1", "2026-01-01", "0000-01", "garbage"} {
		t.Run(month, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/api/v1/calendar", nil)
			addLocalSession(t, r)
			w := httptest.NewRecorder()
			h.GetCalendar(w, r, api.GetCalendarParams{Month: month})
			assertJSONError(t, w, 400, api.ErrorCodeInvalidRequest, testCatalog(t).Text(i18n.KeyErrorInvalidRequest))
		})
	}
}

func TestWrappedServiceErrors(t *testing.T) {
	h := newTestServer(config.Config{}, nil, nil, testCatalog(t), clock.System{})
	for _, tc := range []struct {
		err    error
		status int
		code   api.ErrorCode
		key    string
	}{
		{ErrUnauthenticated, 401, api.ErrorCodeUnauthorized, i18n.KeyErrorUnauthorized},
		{journal.ErrAuthRequired, 401, api.ErrorCodeUnauthorized, i18n.KeyErrorUnauthorized},
		{journal.ErrUnavailable, 503, api.ErrorCodeTemporarilyUnavailable, i18n.KeyErrorEntryUnavailable},
		{context.DeadlineExceeded, 503, api.ErrorCodeTemporarilyUnavailable, i18n.KeyErrorEntryUnavailable},
		{journal.ErrConflict, 409, api.ErrorCodeConflict, i18n.KeyErrorConflict},
		{journal.ErrNotFound, 404, api.ErrorCodeNotFound, i18n.KeyErrorEntryUnavailable},
		{journal.ErrFutureDate, 400, api.ErrorCodeFutureDate, i18n.KeyErrorFutureDate},
		{journal.ErrInvalidDate, 400, api.ErrorCodeInvalidDate, i18n.KeyErrorInvalidDate},
		{journal.ErrInvalidText, 400, api.ErrorCodeInvalidText, i18n.KeyErrorInvalidText},
		{journal.ErrInvalidPagination, 400, api.ErrorCodeInvalidPagination, i18n.KeyErrorPagination},
		{fmt.Errorf("private storage details"), 500, api.ErrorCodeInternalError, i18n.KeyErrorInternal},
	} {
		t.Run(tc.err.Error(), func(t *testing.T) {
			w := httptest.NewRecorder()
			h.writeServiceError(w, fmt.Errorf("adapter: %w", tc.err))
			assertJSONError(t, w, tc.status, tc.code, testCatalog(t).Text(tc.key))
		})
	}
}
