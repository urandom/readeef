//go:build cgo
// +build cgo

package freshrss

import (
	dbsql "database/sql"
	"encoding/json"
	"fmt"
	"io/ioutil"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/urandom/readeef/config"
	"github.com/urandom/readeef/content"
	"github.com/urandom/readeef/content/processor"
	"github.com/urandom/readeef/content/repo/sql"
	_ "github.com/urandom/readeef/content/repo/sql/db/sqlite3"
	"github.com/urandom/readeef/log"
	"github.com/urandom/readeef/parser"
)

type testManager struct {
	feed    content.Feed
	removed content.FeedID
}

func (m *testManager) AddFeedByLink(link string) (content.Feed, error) {
	if link != m.feed.Link {
		return content.Feed{}, content.ErrNoContent
	}
	return m.feed, nil
}

func (m *testManager) RemoveFeed(f content.Feed) { m.removed = f.ID }

type client struct {
	t       *testing.T
	handler http.Handler
	auth    string
}

func (c client) request(path string, form url.Values, code int) string {
	c.t.Helper()
	method := "GET"
	if form != nil {
		method = "POST"
	}
	if path != "/accounts/ClientLogin" {
		path = "/reader/api/0/" + path
	}
	r := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Authorization", c.auth)
	w := httptest.NewRecorder()
	c.handler.ServeHTTP(w, r)
	if w.Code != code {
		c.t.Fatalf("%s returned %d, want %d: %s", path, w.Code, code, w.Body)
	}
	return w.Body.String()
}

func (c client) check(path string, form url.Values, fragments ...string) {
	c.t.Helper()
	body := c.request(path, form, 200)
	if !json.Valid([]byte(body)) {
		c.t.Fatalf("invalid JSON: %s", body)
	}
	for _, fragment := range fragments {
		if !strings.Contains(body, fragment) {
			c.t.Fatalf("%s missing %q in %s", path, fragment, body)
		}
	}
}

func TestFreshRSSSync(t *testing.T) {
	var cfg config.Log
	cfg.Converted.Writer = ioutil.Discard
	logger := log.WithStd(cfg)
	dsn := fmt.Sprintf("file:sync%d?mode=memory&cache=shared", time.Now().UnixNano())
	service, err := sql.NewService("sqlite3", dsn, logger)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(err)
	u := content.User{Login: "reader", Active: true, Email: "reader@example.org"}
	must(u.Password("password", nil))
	must(service.UserRepo().Update(u))

	manager := &testManager{feed: content.Feed{Link: "https://example.org/feed"}}
	f := &manager.feed
	parsed := parser.Feed{Title: "News", SiteLink: "https://example.org/"}
	for i := 1; i <= 16; i++ {
		parsed.Articles = append(parsed.Articles, parser.Article{
			Link: fmt.Sprintf("https://example.org/%d", i), Title: fmt.Sprintf("Story %d", i),
			Description: "Hello", Date: time.Unix(1000+int64(i), 0).UTC(),
		})
	}
	f.Refresh(parsed)
	start := time.Now().UnixNano() / 1000
	newArticles, err := service.FeedRepo().Update(f)
	must(err)
	if len(newArticles) != 16 {
		t.Fatalf("created %d articles", len(newArticles))
	}
	if newArticles[0].CrawledAt < start {
		t.Fatal("new import did not record its crawl time")
	}
	// Space the original imports one second apart, independently of the
	// publication dates. A later refresh must leave these times untouched.
	database, err := dbsql.Open("sqlite3", dsn)
	must(err)
	defer database.Close()
	_, err = database.Exec("UPDATE articles SET crawled_at = (2000 + id) * 1000000")
	must(err)
	_, err = service.FeedRepo().Update(f)
	must(err)
	c := client{t: t, handler: Handler(service, manager, []processor.Article{processor.ProxyHTTP{}}, nil, 2, logger)}
	c.request("user-info", nil, 401)
	c.request("/accounts/ClientLogin", url.Values{"Email": {"reader"}, "Passwd": {"wrong"}}, 401)
	login := c.request("/accounts/ClientLogin", url.Values{"Email": {"reader"}, "Passwd": {"password"}}, 200)
	parts := strings.Split(login, "\nAuth=")
	if len(parts) != 2 || !strings.HasPrefix(login, "SID=reader/") {
		t.Fatalf("invalid login response %q", login)
	}
	c.auth = "GoogleLogin auth=" + strings.TrimSpace(parts[1])
	forged := c
	forged.auth += "0"
	forged.request("token", nil, 401)
	c.check("user-info", nil, `"userName":"reader"`, `"userEmail":"reader@example.org"`)
	token := c.request("token", nil, 200)
	if len(token) != 57 {
		t.Fatalf("invalid token length %d", len(token))
	}
	c.check("subscription/list", nil, `"subscriptions":[]`)
	c.check("stream/items/contents", url.Values{"i": {"16"}}, `"items":[]`)
	c.request("mark-all-as-read", url.Values{"s": {"feed/1"}}, 404)
	c.check("subscription/quickadd", url.Values{"quickadd": {f.Link}}, `"streamId":"feed/1"`)
	c.request("subscription/edit", url.Values{"ac": {"edit"}, "s": {"feed/1"}, "a": {labelPrefix + "A B", labelPrefix + "All"}}, 200)
	c.check("tag/list", nil, labelPrefix+"A B", `"type":"folder"`)
	c.check("subscription/list", nil, `"title":"News"`, `"label":"All"`, `"htmlUrl":"https://example.org/"`)
	must(service.ArticleRepo().Read(false, u))
	c.check("unread-count", nil, `"max":16`, `"newestItemTimestampUsec":"2016000000"`, labelPrefix+"A B")
	c.check("stream/items/ids?s="+readingList+"&n=50", nil, `"itemRefs":[{"id":"16"},{"id":"15"}]`, `"continuation":"15"`)
	c.check("stream/items/ids?s=feed/1&c=15", nil, `"itemRefs":[{"id":"14"},{"id":"13"}]`)
	c.check("stream/items/ids?s=feed/1&c=2&r=o&ot=2014", nil, `"itemRefs":[{"id":"15"},{"id":"16"}]`)
	c.check("stream/items/ids?s=feed/1&c=15&nt=2003", nil, `"itemRefs":[{"id":"2"},{"id":"1"}]`)
	c.check("stream/contents/reading-list?ot=2015", nil, `"published":1016`, `"timestampUsec":"2016000000"`, `"crawlTimeMsec":"2016000"`)
	c.request("stream/items/ids?ot=9223372036854775807", nil, 400)
	c.check("stream/contents/reading-list?n=1&c=16", nil, "Story 15", `"continuation":"15"`)
	c.check("stream/contents/"+labelPrefix+"A%20B?n=1", nil, itemPrefix+"0000000000000010", `"content":"Hello"`, `"streamId":"feed/1"`, unread)
	c.check("stream/items/contents", url.Values{"i": {"16", itemPrefix + "000000000000000f"}}, "Story 16", "Story 15")

	c.request("stream/items/contents", url.Values{"i": {"1", "2", "3"}}, 400)
	c.request("edit-tag", url.Values{"i": {"1", "2", "3"}, "a": {read}}, 200)
	c.check("unread-count", nil, `"max":13`)
	c.request("edit-tag", url.Values{"i": {"1", "2", "3"}, "r": {read}}, 200)
	c.request("edit-tag", url.Values{"i": {"1", "2", "bad"}, "a": {read}}, 400)
	c.request("edit-tag", url.Values{"i": {"1"}, "a": {read}, "T": {"invalid"}}, 401)
	c.request("edit-tag", url.Values{"a": {read}}, 400)
	c.request("edit-tag", url.Values{"i": {"1", "invalid"}, "a": {read}}, 400)
	c.request("mark-all-as-read", url.Values{"s": {labelPrefix + "missing"}}, 404)
	c.request("mark-all-as-read", url.Values{"s": {"feed/0"}}, 400)
	c.check("unread-count", nil, `"max":16`)
	c.request("edit-tag", url.Values{"i": {"15", itemPrefix + "0000000000000010"}, "a": {read, starred}, "T": {token}}, 200)
	c.check("stream/contents?s="+starred, nil, "Story 16", "Story 15", read, starred)
	c.check("stream/items/ids?s="+readingList+"&xt="+starred, nil, `"id":"14"`)
	c.check("stream/items/ids?s="+readingList+"&xt="+read, nil, `"id":"14"`)
	c.request("edit-tag", url.Values{"i": {"16"}, "r": {read, starred}}, 200)
	c.check("stream/items/ids?s="+starred, nil, `"itemRefs":[{"id":"15"}]`)
	c.request("mark-all-as-read", url.Values{"s": {labelPrefix + "All"}, "ts": {"2014000000"}}, 200)
	c.check("stream/items/ids?s="+unread, nil, `"itemRefs":[{"id":"16"}]`)
	c.request("mark-all-as-read", url.Values{"s": {"feed/1"}, "ts": {"2016000000"}}, 200)
	c.check("unread-count", nil, `"max":0`)

	c.request("rename-tag", url.Values{"s": {labelPrefix + "All"}, "dest": {labelPrefix + "New"}}, 200)
	c.request("disable-tag", url.Values{"s": {labelPrefix + "A B"}}, 200)
	c.check("subscription/list", nil, `"label":"New"`)
	other := u
	other.Login = "other"
	must(service.UserRepo().Update(other))
	must(service.FeedRepo().AttachTo(*f, other))
	must(service.ArticleRepo().Read(false, other))
	c.request("mark-all-as-read", url.Values{"s": {readingList}}, 200)
	otherUnread, err := service.ArticleRepo().Count(other, content.UnreadOnly)
	must(err)
	if otherUnread != 16 {
		t.Fatalf("changed another user's unread count to %d", otherUnread)
	}
	c.request("subscription/edit", url.Values{"ac": {"unsubscribe"}, "s": {"feed/1"}}, 200)
	if manager.removed != 0 || strings.Contains(c.request("tag/list", nil, 200), labelPrefix+"New") {
		t.Fatal("unsubscribing left a stale folder or removed a shared feed")
	}
	must(service.FeedRepo().DetachFrom(*f, other))
	c.request("subscription/edit", url.Values{"ac": {"subscribe"}, "s": {"feed/" + f.Link}}, 200)
	c.request("subscription/edit", url.Values{"ac": {"unsubscribe"}, "s": {"feed/1"}}, 200)
	c.check("subscription/list", nil, `"subscriptions":[]`)
	if manager.removed != f.ID {
		t.Fatal("feed is still being updated")
	}
	u.Active = false
	must(service.UserRepo().Update(u))
	c.request("token", nil, 401)
	c.request("/accounts/ClientLogin", url.Values{"Email": {"reader"}, "Passwd": {"password"}}, 401)
	u.Active = true
	must(u.Password("new password", nil))
	must(service.UserRepo().Update(u))
	c.request("token", nil, 401)
}
