package middleware

import (
	"net/http"
	"net/url"
	"time"

	"myjournal-app/internal/core/journal"
)

const TimeZoneCookie = "mj_tz"

// TimeZone resolves the browser's IANA location once per request. Invalid,
// missing, and host-dependent Local values fall back to UTC.
func TimeZone(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		location := time.UTC
		if cookie, err := r.Cookie(TimeZoneCookie); err == nil && len(cookie.Value) <= 128 {
			if name, err := url.PathUnescape(cookie.Value); err == nil {
				location = journal.ParseTimeZone(name)
			}
		}
		next.ServeHTTP(w, r.WithContext(journal.WithTimeZone(r.Context(), location)))
	})
}
