// Package freshrss implements the Google Reader API used by FreshRSS clients.
package freshrss

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi"
	"github.com/urandom/readeef/content"
	"github.com/urandom/readeef/content/processor"
	"github.com/urandom/readeef/content/repo"
	"github.com/urandom/readeef/log"
)

type feedManager interface {
	AddFeedByLink(string) (content.Feed, error)
	RemoveFeed(content.Feed)
}

type server struct {
	service    repo.Service
	manager    feedManager
	processors processor.Articles
	secret     []byte
	limit      int
	log        log.Log
}

type result map[string]interface{}
type action func(content.User, *http.Request) (interface{}, error)

var errBadRequest = errors.New("invalid request")

// Handler serves requests relative to the client's greader.php URL.
func Handler(service repo.Service, manager feedManager, processors []processor.Article,
	secret []byte, limit int, logger log.Log) http.Handler {
	s := &server{service: service, manager: manager, secret: secret, limit: limit, log: logger}
	for _, p := range processors {
		switch p.(type) {
		case processor.ProxyHTTP, *processor.ProxyHTTP:
			// External readers cannot use the web UI's relative proxy URLs.
		default:
			s.processors = append(s.processors, p)
		}
	}

	r := chi.NewRouter()
	r.Get("/", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "OK") })
	r.Post("/accounts/ClientLogin", s.login)
	r.Route("/reader/api/0", func(r chi.Router) {
		r.Get("/token", s.auth(s.token))
		r.Get("/user-info", s.auth(userInfo))
		r.Get("/tag/list", s.auth(s.tags))
		r.Get("/subscription/list", s.auth(s.subscriptions))
		r.Get("/unread-count", s.auth(s.unreadCount))
		r.Get("/stream/contents", s.auth(s.contents))
		r.Get("/stream/contents/*", s.auth(s.contents))
		r.Get("/stream/items/ids", s.auth(s.itemIDs))
		r.Post("/stream/items/contents", s.auth(s.items))
		r.Post("/edit-tag", s.auth(s.editTag))
		r.Post("/mark-all-as-read", s.auth(s.markRead))
		r.Post("/subscription/quickadd", s.auth(s.quickAdd))
		r.Post("/subscription/edit", s.auth(s.editSubscription))
		r.Post("/rename-tag", s.auth(s.renameTag))
		r.Post("/disable-tag", s.auth(s.disableTag))
	})
	return r
}

// Bind both credentials to the current password hash, including when the
// server has no configured secret. Keep the two token purposes distinct.
func (s *server) credential(u content.User, purpose string) string {
	mac := hmac.New(sha256.New, u.Hash)
	fmt.Fprintf(mac, "freshrss/%s/%s/%s", purpose, url.PathEscape(string(u.Login)), s.secret)
	return fmt.Sprintf("%x", mac.Sum(nil))
}

func (s *server) login(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if err := parseForm(r); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	login, pass := r.PostFormValue("Email"), r.PostFormValue("Passwd")
	if login == "" || pass == "" {
		http.Error(w, "Error=BadAuthentication", http.StatusBadRequest)
		return
	}
	u, err := s.service.UserRepo().Get(content.Login(login))
	if err == nil && u.Active && len(u.Hash) > 0 {
		if ok, err := u.Authenticate(pass, s.secret); err == nil && ok {
			auth := url.PathEscape(login) + "/" + s.credential(u, "auth")[:40]
			fmt.Fprintf(w, "SID=%s\nLSID=null\nAuth=%s\n", auth, auth)
			return
		}
	}
	unauthorized(w)
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("Google-Bad-Token", "true")
	http.Error(w, "Error=BadAuthentication", http.StatusUnauthorized)
}

func parseForm(r *http.Request) error {
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		return r.ParseMultipartForm(0)
	}
	return r.ParseForm()
}

func (s *server) authenticate(header string) (content.User, bool) {
	const prefix = "GoogleLogin auth="
	if !strings.HasPrefix(header, prefix) {
		return content.User{}, false
	}
	parts := strings.SplitN(header[len(prefix):], "/", 2)
	login, err := url.PathUnescape(parts[0])
	if err != nil || login == "" || len(parts) != 2 {
		return content.User{}, false
	}
	u, err := s.service.UserRepo().Get(content.Login(login))
	return u, err == nil && u.Active && len(u.Hash) > 0 &&
		hmac.Equal([]byte(parts[1]), []byte(s.credential(u, "auth")[:40]))
}

func (s *server) token(u content.User, _ *http.Request) (interface{}, error) {
	return s.credential(u, "edit")[:57], nil
}

func userInfo(u content.User, _ *http.Request) (interface{}, error) {
	return result{"userId": u.Login, "userName": u.Login, "userProfileId": u.Login, "userEmail": u.Email}, nil
}

func (s *server) auth(fn action) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		u, ok := s.authenticate(r.Header.Get("Authorization"))
		if !ok {
			unauthorized(w)
			return
		}
		if err := parseForm(r); err != nil {
			http.Error(w, "Bad request", http.StatusBadRequest)
			return
		}
		// FreshRSS also accepts clients that omit T or send a literal "x".
		if t := strings.TrimSpace(r.Form.Get("T")); t != "" && t != "x" &&
			!hmac.Equal([]byte(t), []byte(s.credential(u, "edit")[:57])) {
			unauthorized(w)
			return
		}

		data, err := fn(u, r)
		switch {
		case err == errBadRequest:
			http.Error(w, "Bad request", http.StatusBadRequest)
		case content.IsNoContent(err):
			http.Error(w, "Not found", http.StatusNotFound)
		case err != nil:
			s.log.Printf("FreshRSS request failed: %+v", err)
			http.Error(w, "Internal server error", http.StatusInternalServerError)
		default:
			if str, ok := data.(string); ok {
				fmt.Fprint(w, str)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(data); err != nil {
				s.log.Printf("Writing FreshRSS response: %v", err)
			}
		}
	}
}
