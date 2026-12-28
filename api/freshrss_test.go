package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi"
	"github.com/urandom/readeef/api/token"
	"github.com/urandom/readeef/config"
)

func TestEmulatorRoutes(t *testing.T) {
	cfg := config.Config{}
	middleware := func(h http.Handler) http.Handler { return h }
	router := func() http.Handler {
		r := chi.NewRouter()
		r.Route("/api/v2", func(r chi.Router) {
			r.Get("/", http.NotFound)
			for _, sub := range emulatorRoutes(context.Background(), nil, nil, nil, nil, nil, token.BoltStorage{}, cfg, logger, middleware, middleware) {
				r.Route(sub.path, sub.route)
			}
		})
		return r
	}
	const base = "/api/v2"
	check := func(h http.Handler, path string, status int) {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", base+path, nil))
		if w.Code != status {
			t.Fatalf("%s returned %d, want %d", path, w.Code, status)
		}
	}
	check(router(), "/miniflux/v1/me", http.StatusNotFound)
	check(router(), "/freshrss/reader/api/0/token", http.StatusNotFound)
	cfg.API.Emulators = []string{"freshrss", "miniflux"}
	h := router()
	check(h, "/miniflux/healthcheck", http.StatusOK)
	check(h, "/miniflux/v1/me", http.StatusUnauthorized)
	for _, prefix := range []string{"", "/greader.php", "/api/greader.php"} {
		check(h, "/freshrss"+prefix, http.StatusOK)
		check(h, "/freshrss"+prefix+"/reader/api/0/token", http.StatusUnauthorized)
	}
}
