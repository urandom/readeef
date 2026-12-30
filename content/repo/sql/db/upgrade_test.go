//go:build cgo
// +build cgo

package db_test

import (
	"database/sql"
	"io/ioutil"
	"path/filepath"
	"testing"
	"time"

	"github.com/urandom/readeef/config"
	"github.com/urandom/readeef/content/repo/sql/db"
	_ "github.com/urandom/readeef/content/repo/sql/db/sqlite3"
	"github.com/urandom/readeef/log"
)

func TestUpgrade4To5(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v4.db")
	old, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = old.Exec(`
		CREATE TABLE readeef (db_version INTEGER);
		INSERT INTO readeef VALUES(4);
		CREATE TABLE users (login TEXT PRIMARY KEY);
		INSERT INTO users VALUES('existing');
		CREATE TABLE articles (id INTEGER PRIMARY KEY, feed_id INTEGER, title TEXT, link TEXT, date TIMESTAMP);
		INSERT INTO articles VALUES (1, 1, 'old', 'https://example.org/old', '2000-01-01');`)
	if err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	var cfg config.Log
	cfg.Converted.Writer = ioutil.Discard
	start := time.Now().UnixNano() / 1000
	var first int64
	for i := 0; i < 2; i++ {
		database := db.New(log.WithStd(cfg))
		if err := database.Open("sqlite3", path); err != nil {
			t.Fatal(err)
		}
		var version int
		var account string
		var crawled int64
		if err := database.QueryRow("SELECT db_version, account_id, crawled_at FROM readeef, users, articles").Scan(&version, &account, &crawled); err != nil {
			t.Fatal(err)
		}
		if version != 5 || account != "" || crawled < start || (i > 0 && first != crawled) {
			t.Fatalf("open %d: version %d, legacy account %q, crawl time %d", i, version, account, crawled)
		}
		first = crawled
		if err := database.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
