//go:build cgo
// +build cgo

package sql

import (
	"io/ioutil"
	"path/filepath"
	"testing"
	"time"

	"github.com/urandom/readeef/config"
	"github.com/urandom/readeef/content"
	_ "github.com/urandom/readeef/content/repo/sql/db/sqlite3"
	"github.com/urandom/readeef/log"
	"github.com/urandom/readeef/parser"
)

func changeFixture(t *testing.T) (articleRepo, content.User) {
	t.Helper()
	var cfg config.Log
	cfg.Converted.Writer = ioutil.Discard
	s, err := NewService("sqlite3", "file:"+filepath.Join(t.TempDir(), "data.db")+"?cache=shared&_foreign_keys=1", log.WithStd(cfg))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.article.db.Close() })
	s.TrackArticleChanges()
	u := content.User{Login: "reader"}
	if err := s.UserRepo().Update(u); err != nil {
		t.Fatal(err)
	}
	f := content.Feed{Link: "https://example.org"}
	f.Refresh(parser.Feed{Articles: []parser.Article{
		{Link: f.Link + "/1", Date: time.Unix(1, 0)},
		{Link: f.Link + "/2", Date: time.Unix(2, 0)},
	}})
	if _, err := s.FeedRepo().Update(&f); err != nil {
		t.Fatal(err)
	}
	if err := s.FeedRepo().AttachTo(f, u); err != nil {
		t.Fatal(err)
	}
	return s.article, u
}

func TestTrackedStateRetriesLockedTransaction(t *testing.T) {
	r, u := changeFixture(t)
	tx, err := r.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec("UPDATE users SET active=active"); err != nil {
		t.Fatal(err)
	}
	released := make(chan error, 1)
	time.AfterFunc(100*time.Millisecond, func() { released <- tx.Commit() })
	cutoff := time.Now().UTC()
	err = r.Read(false, u)
	if releaseErr := <-released; releaseErr != nil {
		t.Fatal(releaseErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	n, err := r.Count(u, content.Changes(cutoff, time.Time{}), content.UnreadOnly)
	if err != nil || n != 2 {
		t.Fatalf("got %d changed unread articles: %v", n, err)
	}
}

func TestTrackUnreadExpiration(t *testing.T) {
	r, u := changeFixture(t)
	if err := r.Read(false, u); err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.Exec("UPDATE users_articles_unread SET insert_date='2000-01-01' WHERE article_id=1"); err != nil {
		t.Fatal(err)
	}
	cutoff := time.Now().UTC()
	if err := r.RemoveStaleUnreadRecords(); err != nil {
		t.Fatal(err)
	}
	rows, err := r.ForUser(u, content.Changes(cutoff, time.Time{}))
	if err != nil || len(rows) != 1 || rows[0].ID != 1 || !rows[0].Read {
		t.Fatalf("expected just the expired entry as read, got %+v, %v", rows, err)
	}
	n, err := r.Count(u, content.UnreadOnly)
	if err != nil || n != 1 {
		t.Fatalf("got %d unread articles: %v", n, err)
	}
}
