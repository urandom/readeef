//go:build cgo
// +build cgo

package miniflux

import (
	"encoding/json"
	"fmt"
	"io/ioutil"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/boltdb/bolt"
	"github.com/urandom/readeef/config"
	"github.com/urandom/readeef/content"
	"github.com/urandom/readeef/content/processor"
	"github.com/urandom/readeef/content/repo/sql"
	_ "github.com/urandom/readeef/content/repo/sql/db/sqlite3"
	"github.com/urandom/readeef/log"
	"github.com/urandom/readeef/parser"
)

type testServer struct {
	t *testing.T
	http.Handler
	service sql.Service
	manager *testManager
	db      *bolt.DB
	user    content.User
	token   string
}

type testManager struct {
	onAdd     func()
	feed      content.Feed
	removed   content.FeedID
	refreshed []content.FeedID
}

func (m *testManager) RefreshFeed(f content.Feed) error {
	m.refreshed = []content.FeedID{f.ID}
	return nil
}

func (m *testManager) RefreshFeeds(ids []content.FeedID) { m.refreshed = ids }

func (m *testManager) AddFeedByLink(string) (content.Feed, error) {
	if m.onAdd != nil {
		m.onAdd()
	}
	return m.feed, nil
}
func (m *testManager) DiscoverFeeds(string) ([]content.Feed, error) {
	return []content.Feed{m.feed}, nil
}
func (m *testManager) RemoveFeed(f content.Feed) { m.removed = f.ID }

func (c *testServer) must(err error) {
	c.t.Helper()
	if err != nil {
		c.t.Fatal(err)
	}
}

func (c *testServer) request(method, path, body string, status int, dst interface{}) string {
	c.t.Helper()
	r := httptest.NewRequest(method, "/v1/"+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.SetBasicAuth(string(c.user.Login), "password")
	if c.token != "" {
		r.Header.Set("X-Auth-Token", c.token)
	}
	w := httptest.NewRecorder()
	c.ServeHTTP(w, r)
	if w.Code != status {
		c.t.Fatalf("%s %s: got %d, want %d: %s", method, path, w.Code, status, w.Body)
	}
	if status == 204 && w.Body.Len() != 0 {
		c.t.Fatalf("%s: unexpected body %s", path, w.Body)
	}
	if status >= 400 && !strings.Contains(w.Body.String(), `"error_message"`) {
		c.t.Fatalf("%s: missing JSON error: %s", path, w.Body)
	}
	if dst != nil {
		c.must(json.Unmarshal(w.Body.Bytes(), dst))
	}
	return w.Body.String()
}

func newTestServer(t *testing.T) *testServer {
	t.Helper()
	c := &testServer{t: t, manager: &testManager{}, user: content.User{Login: "reader", Active: true}}
	var cfg config.Log
	cfg.Converted.Writer = ioutil.Discard
	logger := log.WithStd(cfg)
	var err error
	c.service, err = sql.NewService("sqlite3", fmt.Sprintf("file:test%d?mode=memory&cache=shared", time.Now().UnixNano()), logger)
	c.must(err)
	c.service.TrackArticleChanges()
	c.db, err = bolt.Open(filepath.Join(t.TempDir(), "tokens.db"), 0600, nil)
	c.must(err)
	t.Cleanup(func() { c.db.Close() })
	c.must(c.user.Password("password", nil))
	c.must(c.service.UserRepo().Update(c.user))
	c.Handler = Handler(c.service, c.manager, []processor.Article{processor.ProxyHTTP{}}, nil, c.db, nil, 2, logger)
	return c
}

func (c *testServer) addFeed(name string, u content.User) content.Feed {
	c.t.Helper()
	f := content.Feed{Link: "https://example.org/" + name}
	p := parser.Feed{Title: name, SiteLink: "https://example.org/"}
	for i := 1; i <= 3; i++ {
		p.Articles = append(p.Articles, parser.Article{Link: fmt.Sprintf("%s/%d", f.Link, i), Title: fmt.Sprintf("Story %d", i),
			Description: "<p>Hello</p>", Date: time.Unix(1000+int64(i), 0).UTC()})
	}
	f.Refresh(p)
	_, err := c.service.FeedRepo().Update(&f)
	c.must(err)
	c.must(c.service.FeedRepo().AttachTo(f, u))
	c.manager.feed = f
	return f
}

func (c *testServer) key() string {
	c.t.Helper()
	var key apiKey
	c.request("POST", "api-keys", `{"description":"phone"}`, 201, &key)
	if key.Token == "" || key.UserID != userID(c.user) {
		c.t.Fatal("missing key or wrong owner")
	}
	return key.Token
}

func TestAuthentication(t *testing.T) {
	c := newTestServer(t)
	w := httptest.NewRecorder()
	c.ServeHTTP(w, httptest.NewRequest("GET", "/v1/me", nil))
	if w.Code != 401 || w.Header().Get("WWW-Authenticate") == "" {
		t.Fatal("expected Basic challenge")
	}
	c.request("GET", "me", "", 200, nil)
	c.token = c.key()
	c.request("POST", "api-keys", `{"description":"phone"}`, 400, nil)
	keys := c.request("GET", "api-keys", "", 200, nil)
	if strings.Contains(keys, c.token) || !strings.Contains(keys, "phone") {
		t.Fatalf("wrong API key list: %s", keys)
	}
	c.token += "x"
	c.request("GET", "version", "", 401, nil)
	c.token = strings.TrimSuffix(c.token, "x")
	c.request("DELETE", "api-keys/1", "", 204, nil)
	c.request("GET", "me", "", 401, nil)
	c.token = ""
	c.token = c.key()
	c.user.Active = false
	c.must(c.service.UserRepo().Update(c.user))
	c.request("GET", "me", "", 401, nil)
	c.user.Active = true
	c.must(c.user.Password("changed", nil))
	c.must(c.service.UserRepo().Update(c.user))
	c.request("GET", "me", "", 401, nil)
	c.token = ""
	c.request("GET", "me", "", 401, nil)
}

func TestEntrySync(t *testing.T) {
	c := newTestServer(t)
	c.token = c.key()
	f := c.addFeed("News", c.user)
	other := c.user
	other.Login = "other"
	c.must(c.service.UserRepo().Update(other))
	c.addFeed("Other", other)
	c.must(c.service.FeedRepo().AttachTo(f, other))
	c.must(c.service.ArticleRepo().Read(false, other))

	var list struct {
		Total   int
		Entries []struct {
			ID        int
			Content   string
			Published time.Time `json:"published_at"`
			Feed      feed
		}
	}
	c.request("GET", "entries?order=id&direction=desc&limit=30", "", 200, &list)
	if list.Total != 3 || len(list.Entries) != 2 || list.Entries[0].ID != 3 || list.Entries[0].Content != "<p>Hello</p>" ||
		list.Entries[0].Published.Unix() != 1003 || list.Entries[0].Feed.Category.ID != uncategorized {
		t.Fatalf("bad entry list: %+v", list)
	}
	for _, path := range []string{"entries/4", "feeds/2", "feeds/2/entries", "categories/999/entries", "categories/999/entries/1"} {
		c.request("GET", path, "", 404, nil)
	}
	for _, q := range []string{"status=invalid", "order=bad", "direction=bad", "limit=1001", "feed_id=2", "category_id=999"} {
		c.request("GET", "entries?"+q, "", 400, nil)
	}
	c.request("PUT", "entries", `{"entry_ids":[],"status":"unread"}`, 400, nil)
	c.request("PUT", "entries", `{"entry_ids":[1,0],"starred":true}`, 400, nil)
	c.request("PUT", "entries", `{"entry_ids":[1],"status":"bad","starred":true}`, 400, nil)
	c.request("PUT", "entries", `{"entry_ids":[1],"status":"unread"}{}`, 400, nil)

	checkIDs := func(query, want string, total int) {
		t.Helper()
		var result struct {
			Total int
			IDs   []int `json:"entry_ids"`
		}
		c.request("GET", "entries/ids?"+query, "", 200, &result)
		if result.Total != total || result.IDs == nil || fmt.Sprint(result.IDs) != want {
			t.Fatalf("%s: got %+v, want %s (total %d)", query, result, want, total)
		}
	}
	checkIDs("status=unread", "[]", 0)
	checkIDs("search=hello&offset=1&limit=1", "[2]", 3)
	checkIDs("after_entry_id=1&published_before=1003&order=published_at", "[2]", 1)
	c.request("PUT", "entries", `{"entry_ids":[1,2,4],"status":"unread","starred":true}`, 204, nil)
	checkIDs("status=unread&starred=true", "[2 1]", 2)
	checkIDs("changed_after=2000&order=changed_at", "[2 1]", 2)
	c.request("PUT", "entries/1/bookmark", "", 204, nil)
	checkIDs("starred=false&order=status", "[1 3]", 2)
	c.request("PUT", "entries/1/star", "", 204, nil)
	checkIDs("starred=true", "[2 1]", 2)
	c.request("GET", "feeds/1/entries/1", "", 200, nil)
	c.request("PUT", "entries/4/star", "", 404, nil)
	c.request("PUT", "users/0/mark-all-as-read", "", 400, nil)
	c.request("PUT", "users/2/mark-all-as-read", "", 403, nil)
	c.request("PUT", "feeds/2/mark-all-as-read", "", 404, nil)
	c.request("PUT", "feeds/1/mark-all-as-read", "", 204, nil)
	checkIDs("status=unread", "[]", 0)
	c.must(c.service.ArticleRepo().Read(false, c.user, content.IDs([]content.ArticleID{3})))
	checkIDs("status=unread&changed_after=2000", "[3]", 1)
	c.request("PUT", fmt.Sprintf("users/%d/mark-all-as-read", userID(c.user)), "", 204, nil)
	checkIDs("status=unread", "[]", 0)
	n, err := c.service.ArticleRepo().Count(other, content.UnreadOnly)
	c.must(err)
	if n != 6 {
		t.Fatalf("changed other user's unread count to %d", n)
	}
}

func TestSubscriptions(t *testing.T) {
	c := newTestServer(t)
	c.token = c.key()
	f := c.addFeed("News", c.user)
	c.must(c.service.FeedRepo().SetUserTags(f, c.user, []*content.Tag{{Value: "First"}, {Value: "Second"}}))
	c.must(c.service.ArticleRepo().Read(false, c.user))
	var cats []category
	c.request("GET", "categories?counts=true", "", 200, &cats)
	if len(cats) != 3 || cats[0].Title != "First" || *cats[0].TotalUnread != 3 || *cats[0].FeedCount != 1 {
		t.Fatalf("bad categories: %+v", cats)
	}
	if got := c.request("GET", "feeds/counters", "", 200, nil); !strings.Contains(got, `"unreads":{"1":3}`) {
		t.Fatal(got)
	}
	var cat category
	c.request("POST", "categories", `{"title":"Tech"}`, 201, &cat)
	c.request("POST", "categories", `{"title":"Tech"}`, 400, nil)
	path := fmt.Sprintf("categories/%d", cat.ID)
	c.request("PUT", path+"/mark-all-as-read", "", 204, nil)
	if got := c.request("GET", path+"/entries", "", 200, nil); !strings.Contains(got, `"entries":[]`) {
		t.Fatal(got)
	}
	c.request("GET", path+"/entries/1", "", 404, nil)
	c.request("PUT", path+"/refresh", "", 204, nil)
	if len(c.manager.refreshed) != 0 {
		t.Fatal("empty category refreshed unrelated feeds")
	}
	c.request("PUT", "feeds/1/refresh", "", 204, nil)
	c.request("PUT", "feeds/refresh", "", 204, nil)
	if len(c.manager.refreshed) != 1 || c.manager.refreshed[0] != f.ID {
		t.Fatal("incorrect refresh scope")
	}
	c.request("PUT", "feeds/1", fmt.Sprintf(`{"title":"Custom","category_id":%d}`, cat.ID), 201, nil)
	c.request("PUT", path, `{"title":"Technology"}`, 201, nil)
	var feeds []feed
	c.request("GET", path+"/feeds", "", 200, &feeds)
	if len(feeds) != 1 || feeds[0].Title != "Custom" || feeds[0].Category.Title != "Technology" || feeds[0].Category.ID != cat.ID {
		t.Fatalf("bad updated feed: %+v", feeds)
	}
	tags, err := c.service.TagRepo().ForFeed(f, c.user)
	c.must(err)
	if len(tags) != 2 || !strings.Contains(fmt.Sprint(tags), "Second") {
		t.Fatalf("lost secondary tag: %v", tags)
	}
	c.request("GET", path+"/entries/1", "", 200, nil)
	c.request("PUT", path+"/mark-all-as-read", "", 204, nil)
	c.request("DELETE", path, "", 204, nil)
	if c.manager.removed != f.ID {
		t.Fatal("last subscription was not removed")
	}
	c.request("POST", "discover", `{"url":"https://example.org"}`, 200, nil)
	c.request("POST", "feeds", `{"feed_url":"file:///tmp/file"}`, 400, nil)
	input := fmt.Sprintf(`{"feed_url":%q}`, f.Link)
	c.request("POST", "feeds", input, 201, nil)
	c.request("POST", "feeds", input, 400, nil)
	c.request("DELETE", "feeds/1", "", 204, nil)
	c.request("DELETE", "feeds/1", "", 404, nil)
}

func TestPreferencesFollowAccount(t *testing.T) {
	c := newTestServer(t)
	c.request("POST", "categories", `{"title":"Private"}`, 201, nil)
	users := c.service.UserRepo()
	u, err := users.Get(c.user.Login)
	c.must(err)
	// Rotating the password must preserve the account's library.
	c.must(u.Password("password", nil))
	c.must(users.Update(u))
	if got := c.request("GET", "categories", "", 200, nil); !strings.Contains(got, "Private") {
		t.Fatal("password rotation lost saved categories")
	}
	c.must(users.Delete(u))
	c.must(users.Update(u))
	if got := c.request("GET", "categories", "", 200, nil); strings.Contains(got, "Private") {
		t.Fatal("new account inherited the deleted user's categories")
	}
}

func TestCategoryChangesDuringDiscovery(t *testing.T) {
	for _, method := range []string{"PUT", "DELETE"} {
		t.Run(method, func(t *testing.T) {
			c := newTestServer(t)
			c.token = c.key()
			f := c.addFeed("discovered", c.user)
			c.must(c.service.FeedRepo().DetachFrom(f, c.user))
			c.request("POST", "categories", `{"title":"Old"}`, 201, nil)
			status := 201
			if method == "DELETE" {
				status = 400
			}
			c.manager.onAdd = func() {
				if method == "DELETE" {
					c.request("DELETE", "categories/2", "", 204, nil)
				} else {
					c.request("PUT", "categories/2", `{"title":"New"}`, 201, nil)
				}
			}
			c.request("POST", "feeds", `{"feed_url":"https://example.org/redirect","category_id":2}`, status, nil)
			if got := c.request("GET", "categories", "", 200, nil); strings.Contains(got, "Old") {
				t.Fatalf("old category was restored: %s", got)
			}
			var list []feed
			c.request("GET", "feeds", "", 200, &list)
			if method == "DELETE" && (len(list) != 0 || c.manager.removed != f.ID) {
				t.Fatal("subscription or worker survived the category deletion")
			}
			if method == "PUT" && (len(list) != 1 || list[0].Category.ID != 2 || list[0].Category.Title != "New") {
				t.Fatalf("feed did not follow the rename: %+v", list)
			}
		})
	}
}
