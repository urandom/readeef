// Package miniflux exposes readeef subscriptions and articles to Miniflux v1 clients.
package miniflux

import (
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"runtime"
	"strconv"
	"sync"

	"github.com/boltdb/bolt"
	"github.com/go-chi/chi"
	"github.com/urandom/readeef/content"
	"github.com/urandom/readeef/content/extract"
	"github.com/urandom/readeef/content/processor"
	"github.com/urandom/readeef/content/repo"
	"github.com/urandom/readeef/log"
)

type feedManager interface {
	AddFeedByLink(string) (content.Feed, error)
	DiscoverFeeds(string) ([]content.Feed, error)
	RemoveFeed(content.Feed)
	RefreshFeed(content.Feed) error
	RefreshFeeds([]content.FeedID)
}

type server struct {
	service    repo.Service
	manager    feedManager
	processors processor.Articles
	extractor  extract.Generator
	db         *bolt.DB
	secret     []byte
	limit      int
	log        log.Log
	edits      sync.Mutex
}

type object map[string]interface{}
type action func(content.User, *http.Request) (interface{}, error)

type apiError struct {
	code    int
	message string
}

func (e apiError) Error() string { return e.message }

func badRequest(message string) error { return apiError{http.StatusBadRequest, message} }

// Handler serves the client base URL, including its /v1 API prefix.
func Handler(service repo.Service, manager feedManager, processors []processor.Article, extractor extract.Generator,
	db *bolt.DB, secret []byte, limit int, logger log.Log) http.Handler {
	s := &server{service: service, manager: manager, extractor: extractor, db: db, secret: secret, limit: limit, log: logger}
	for _, p := range processors {
		switch p.(type) {
		case processor.ProxyHTTP, *processor.ProxyHTTP:
			// The web UI's relative proxy URLs don't work in external clients.
		default:
			s.processors = append(s.processors, p)
		}
	}
	r := chi.NewRouter()
	r.Get("/healthcheck", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "OK") })
	r.Route("/v1", func(r chi.Router) {
		r.Get("/version", s.handle(200, version))
		r.Get("/me", s.handle(200, me))
		r.Get("/api-keys", s.handle(200, s.keys))
		r.Post("/api-keys", s.handle(201, s.createKey))
		r.Delete("/api-keys/{keyID}", s.handle(204, s.deleteKey))
		r.Get("/categories", s.handle(200, s.categories))
		r.Post("/categories", s.handle(201, s.saveCategory))
		r.Put("/categories/{categoryID}", s.handle(201, s.saveCategory))
		r.Delete("/categories/{categoryID}", s.handle(204, s.deleteCategory))
		r.Get("/categories/{categoryID}/feeds", s.handle(200, s.feeds))
		r.Post("/discover", s.handle(200, s.discover))
		r.Get("/feeds", s.handle(200, s.feeds))
		r.Post("/feeds", s.handle(201, s.addFeed))
		r.Get("/feeds/counters", s.handle(200, s.counters))
		r.Get("/feeds/{feedID}", s.handle(200, s.getFeed))
		r.Put("/feeds/{feedID}", s.handle(201, s.editFeed))
		r.Delete("/feeds/{feedID}", s.handle(204, s.deleteFeed))
		r.Put("/feeds/{feedID}/refresh", s.handle(204, s.refreshFeed))
		r.Put("/feeds/refresh", s.handle(204, s.refreshFeeds))
		r.Put("/categories/{categoryID}/refresh", s.handle(204, s.refreshFeeds))
		for _, prefix := range []string{"", "/feeds/{feedID}", "/categories/{categoryID}"} {
			r.Get(prefix+"/entries", s.handle(200, s.entries))
			r.Get(prefix+"/entries/{entryID}", s.handle(200, s.entry))
		}
		for _, prefix := range []string{"/users/{userID}", "/feeds/{feedID}", "/categories/{categoryID}"} {
			r.Put(prefix+"/mark-all-as-read", s.handle(204, s.markRead))
		}
		r.Get("/entries/ids", s.handle(200, s.entryIDs))
		r.Put("/entries", s.handle(204, s.updateEntries))
		r.Put("/entries/{entryID}/bookmark", s.handle(204, s.toggleStar))
		r.Put("/entries/{entryID}/star", s.handle(204, s.toggleStar))
		if extractor != nil {
			r.Get("/entries/{entryID}/fetch-content", s.handle(200, s.fetchContent))
		}
	})
	return r
}

func (s *server) handle(status int, fn action) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		u, err := s.authenticate(r)
		var data interface{}
		code := status
		if err == nil {
			r.Body = http.MaxBytesReader(w, r.Body, 15<<20)
			data, err = fn(u, r)
		}
		if err != nil {
			e, ok := err.(apiError)
			if content.IsNoContent(err) {
				e = apiError{404, "Resource not found."}
			} else if !ok {
				s.log.Printf("Miniflux request failed: %+v", err)
				e = apiError{500, "Internal server error."}
			}
			if e.code == 401 && r.Header.Get("X-Auth-Token") == "" {
				w.Header().Set("WWW-Authenticate", `Basic realm="Restricted"`)
			}
			code, data = e.code, object{"error_message": e.message}
		}
		if code == http.StatusNoContent {
			w.WriteHeader(code)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		if err := json.NewEncoder(w).Encode(data); err != nil {
			s.log.Printf("Writing Miniflux response: %v", err)
		}
	}
}

func decode(r *http.Request, dst interface{}) error {
	if typ, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); typ != "application/json" {
		return apiError{415, "Expected application/json."}
	}
	d := json.NewDecoder(r.Body)
	if d.Decode(dst) != nil || d.Decode(new(interface{})) != io.EOF {
		return badRequest("Invalid JSON.")
	}
	return nil
}

func pathID(r *http.Request, name string) (int64, error) {
	id, err := strconv.ParseInt(chi.URLParam(r, name+"ID"), 10, 64)
	if err != nil || id <= 0 {
		return 0, badRequest("invalid " + name + " ID")
	}
	return id, nil
}

func version(content.User, *http.Request) (interface{}, error) {
	return object{"version": "2.2.0", "commit": "readeef", "build_date": "", "go_version": runtime.Version(),
		"compiler": runtime.Compiler, "arch": runtime.GOARCH, "os": runtime.GOOS}, nil
}

func me(u content.User, _ *http.Request) (interface{}, error) {
	return object{"id": userID(u), "username": u.Login, "is_admin": u.Admin, "timezone": "UTC",
		"language": "en_US", "theme": "light_serif", "entry_sorting_direction": "asc",
		"entry_sorting_order": "published_at", "entries_per_page": 100, "last_login_at": nil}, nil
}
