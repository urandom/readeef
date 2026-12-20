package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi"
	"github.com/urandom/readeef/config"
)

func TestFreshRSSRoutes(t *testing.T) {
	cfg := config.Config{}
	middleware := func(h http.Handler) http.Handler { return h }
	router := func() http.Handler {
		r := chi.NewRouter()
		r.Route("/api/v2", func(r chi.Router) {
			r.Get("/", http.NotFound)
			for _, sub := range emulatorRoutes(context.Background(), nil, nil, nil, nil, cfg, logger, middleware, middleware) {
				r.Route(sub.path, sub.route)
			}
		})
		return r
	}
	const base = "/api/v2/freshrss"
	check := func(h http.Handler, path string, status int) {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", base+path, nil))
		if w.Code != status {
			t.Fatalf("%s returned %d, want %d", path, w.Code, status)
		}
	}
	check(router(), "/reader/api/0/token", http.StatusNotFound)
	cfg.API.Emulators = []string{"freshrss"}
	h := router()
	for _, prefix := range []string{"", "/greader.php", "/api/greader.php"} {
		check(h, prefix, http.StatusOK)
		check(h, prefix+"/reader/api/0/token", http.StatusUnauthorized)
	}
}
