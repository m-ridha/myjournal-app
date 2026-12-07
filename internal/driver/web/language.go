package web

import (
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"myjournal-app/internal/driver/web/api"
	"myjournal-app/internal/driver/web/i18n"
)

const (
	languageRoutePath         = "/settings/language"
	languageCookieName        = "mj_language"
	languagePreferenceSeconds = 365 * 24 * 60 * 60
	maxLanguageFormBytes      = 1024
)

func registerLanguageRoute(r chi.Router, cfg Options, renderer *Renderer) {
	r.Post(languageRoutePath, func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxLanguageFormBytes)
		if err := r.ParseForm(); err != nil {
			api.WriteError(w, http.StatusBadRequest, api.ErrorCodeInvalidRequest, renderer.catalog.Text(i18n.KeyErrorInvalidRequest))
			return
		}
		values := r.PostForm["language"]
		if len(values) != 1 || (values[0] != "en" && values[0] != "id") {
			api.WriteError(w, http.StatusBadRequest, api.ErrorCodeInvalidRequest, renderer.catalog.Text(i18n.KeyErrorInvalidRequest))
			return
		}
		setLanguageCookie(w, values[0], cfg.HTTPS)
		if _, original, ok := publicRoute(r.PostFormValue("return_to")); ok {
			http.Redirect(w, r, localizedPublicPath(values[0], original), http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, languageReturnPath(r.PostFormValue("return_to")), http.StatusSeeOther)
	})
}

// Only return to browser pages, never an external origin or auth/API endpoint.
func languageReturnPath(path string) string {
	switch path {
	case "/", "/sign-in", "/sign-in-failed", "/settings", "/help", "/privacy", "/terms", "/entries", "/calendar", "/oauth/authorize":
		return path
	}
	if strings.HasPrefix(path, "/entries/") {
		if _, err := time.Parse(time.DateOnly, strings.TrimPrefix(path, "/entries/")); err == nil {
			return path
		}
	}
	return "/settings"
}

func setLanguageCookie(w http.ResponseWriter, locale string, secure bool) {
	http.SetCookie(w, &http.Cookie{Name: languageCookieName, Value: locale, Path: "/", MaxAge: languagePreferenceSeconds, HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode})
}
