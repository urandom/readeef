//go:build cgo
// +build cgo

package readeef

import (
	"fmt"
	"io/ioutil"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/urandom/readeef/config"
	"github.com/urandom/readeef/content"
	"github.com/urandom/readeef/content/repo/sql"
	_ "github.com/urandom/readeef/content/repo/sql/db/sqlite3"
	"github.com/urandom/readeef/log"
)

func TestRefreshAfterDeletion(t *testing.T) {
	var cfg config.Config
	cfg.Log.Converted.Writer = ioutil.Discard
	logger := log.WithStd(cfg.Log)
	service, err := sql.NewService("sqlite3", filepath.Join(t.TempDir(), "data.db"), logger)
	if err != nil {
		t.Fatal(err)
	}
	feeds := service.FeedRepo()
	manager := NewFeedManager(feeds, cfg, logger)
	const newLink = "https://example.org/new"
	// Delete the original during the download, before the manager saves it.
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		old, err := feeds.FindByLink("http://" + r.Host + r.URL.Path)
		if err != nil {
			t.Error(err)
			return
		}
		if err := feeds.Delete(old); err != nil {
			t.Error(err)
		}
		if r.URL.Path == "/replace" {
			if _, err := feeds.Update(&content.Feed{Link: newLink}); err != nil {
				t.Error(err)
			}
		}
		fmt.Fprint(w, `<rss><channel><title>Old</title><item><link>https://example.org/item</link></item></channel></rss>`)
	}))
	defer ts.Close()
	for _, path := range []string{"/delete", "/replace"} {
		old := content.Feed{Link: ts.URL + path}
		if _, err := feeds.Update(&old); err != nil {
			t.Fatal(err)
		}
		if err := manager.RefreshFeed(old); !content.IsNoContent(err) {
			t.Fatalf("stale refresh returned %v", err)
		}
		if _, err := feeds.FindByLink(old.Link); !content.IsNoContent(err) {
			t.Fatalf("deleted feed restored: %v", err)
		}
		if path == "/replace" {
			f, err := feeds.Get(old.ID, content.User{})
			if err != nil || f.Link != newLink {
				t.Fatalf("replacement changed: %+v, %v", f, err)
			}
		}
	}
}
