package miniflux

import (
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi"
	"github.com/urandom/readeef/content"
)

type feed struct {
	raw         content.Feed
	tags        []content.Tag
	ID          content.FeedID `json:"id"`
	UserID      int64          `json:"user_id"`
	URL         string         `json:"feed_url"`
	SiteURL     string         `json:"site_url"`
	Title       string         `json:"title"`
	Description string         `json:"description"`
	Category    category       `json:"category"`
	Error       string         `json:"parsing_error_message"`
	Errors      int            `json:"parsing_error_count"`
	Checked     time.Time      `json:"checked_at"`
	NextCheck   time.Time      `json:"next_check_at"`
	Disabled    bool           `json:"disabled"`
	Hidden      bool           `json:"hide_globally"`
	Crawler     bool           `json:"crawler"`
	Icon        object         `json:"icon"`
}

func newFeed(f content.Feed, c category, title string) *feed {
	if title == "" {
		title = f.Title
	}
	item := &feed{raw: f, ID: f.ID, UserID: c.UserID, URL: f.Link, SiteURL: f.SiteLink,
		Title: title, Description: f.Description, Category: c, Error: f.UpdateError,
		Icon: object{"feed_id": f.ID, "icon_id": 0, "external_icon_id": ""}}
	if f.UpdateError != "" {
		item.Errors = 1
	}
	return item
}

func (s *server) feeds(u content.User, r *http.Request) (interface{}, error) {
	l, err := s.library(u)
	if err != nil {
		return nil, err
	}
	var cat int64
	if chi.URLParam(r, "categoryID") != "" {
		cat, err = pathID(r, "category")
		if err != nil {
			return nil, err
		}
		if _, ok := l.categories[cat]; !ok {
			return nil, content.ErrNoContent
		}
	}
	list := make([]*feed, 0, len(l.feeds))
	for _, f := range l.feeds {
		if cat == 0 || f.Category.ID == cat {
			list = append(list, f)
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Errors != list[j].Errors {
			return list[i].Errors > list[j].Errors
		}
		if list[i].Title == list[j].Title {
			return list[i].ID < list[j].ID
		}
		return list[i].Title < list[j].Title
	})
	return list, nil
}

func (s *server) getFeed(u content.User, r *http.Request) (interface{}, error) {
	id, err := pathID(r, "feed")
	if err != nil {
		return nil, err
	}
	l, err := s.library(u)
	if err != nil {
		return nil, err
	}
	f := l.feeds[content.FeedID(id)]
	if f == nil {
		return nil, content.ErrNoContent
	}
	return f, nil
}

func (s *server) counters(u content.User, _ *http.Request) (interface{}, error) {
	feeds, err := s.service.FeedRepo().ForUser(u)
	if err != nil {
		return nil, err
	}
	counts := object{}
	for name, state := range map[string]content.QueryOpt{"reads": content.ReadOnly, "unreads": content.UnreadOnly} {
		m := map[content.FeedID]int64{}
		for _, f := range feeds {
			n, err := s.service.ArticleRepo().Count(u, filters(u), state, content.FeedIDs([]content.FeedID{f.ID}))
			if err != nil {
				return nil, err
			}
			if n != 0 {
				m[f.ID] = n
			}
		}
		counts[name] = m
	}
	return counts, nil
}

func validURL(link string) bool {
	u, err := url.Parse(link)
	return err == nil && u.Hostname() != "" && (u.Scheme == "http" || u.Scheme == "https")
}

func (s *server) refreshFeed(u content.User, r *http.Request) (interface{}, error) {
	id, err := pathID(r, "feed")
	if err != nil {
		return nil, err
	}
	f, err := s.service.FeedRepo().Get(content.FeedID(id), u)
	if err != nil {
		return nil, err
	}
	return nil, s.manager.RefreshFeed(f)
}

func (s *server) refreshFeeds(u content.User, r *http.Request) (interface{}, error) {
	l, err := s.library(u)
	if err != nil {
		return nil, err
	}
	ids, err := l.scope(r, nil)
	if err != nil {
		return nil, err
	}
	if ids == nil {
		for id := range l.feeds {
			ids = append(ids, id)
		}
	}
	if len(ids) > 0 {
		s.manager.RefreshFeeds(ids)
	}
	return nil, nil
}

func (s *server) discover(_ content.User, r *http.Request) (interface{}, error) {
	var input struct{ URL string }
	if err := decode(r, &input); err != nil {
		return nil, err
	}
	if !validURL(input.URL) {
		return nil, badRequest("Invalid site URL.")
	}
	feeds, err := s.manager.DiscoverFeeds(input.URL)
	if err != nil {
		return nil, err
	}
	if len(feeds) == 0 {
		return nil, content.ErrNoContent
	}
	list := make([]object, len(feeds))
	for i, f := range feeds {
		list[i] = object{"title": f.Title, "url": f.Link, "type": "rss"}
	}
	return list, nil
}

type feedInput struct {
	URL        string  `json:"feed_url"`
	CategoryID *int64  `json:"category_id"`
	Title      *string `json:"title"`
}

func (s *server) addFeed(u content.User, r *http.Request) (interface{}, error) {
	var input feedInput
	if err := decode(r, &input); err != nil {
		return nil, err
	}
	if !validURL(input.URL) {
		return nil, badRequest("Invalid feed URL.")
	}
	cat := int64(uncategorized)
	if input.CategoryID != nil {
		cat = *input.CategoryID
	}
	l, err := s.library(u)
	if err != nil {
		return nil, err
	}
	if _, ok := l.categories[cat]; !ok {
		return nil, badRequest("invalid category ID")
	}
	feeds := s.service.FeedRepo()
	f, err := feeds.FindByLink(input.URL)
	if content.IsNoContent(err) {
		f, err = s.manager.AddFeedByLink(input.URL)
	}
	if err != nil {
		return nil, err
	}
	s.edits.Lock()
	defer s.edits.Unlock()
	// Discovery may have taken long enough for a concurrent rename or deletion.
	if cat != uncategorized {
		l, err = s.loadLibrary(u)
		if err != nil {
			return nil, err
		}
		if _, ok := l.categories[cat]; !ok {
			// Discovery may already have started a new worker.
			if users, err := feeds.Users(f); err == nil && len(users) == 0 {
				s.manager.RemoveFeed(f)
			}
			return nil, badRequest("invalid category ID")
		}
	}
	if _, err = feeds.Get(f.ID, u); err == nil {
		return nil, badRequest("This feed already exists.")
	} else if !content.IsNoContent(err) {
		return nil, err
	}
	if err := feeds.AttachTo(f, u); err != nil {
		return nil, err
	}
	if cat != uncategorized {
		tag := &content.Tag{Value: content.TagValue(l.categories[cat].Title)}
		if err := feeds.SetUserTags(f, u, []*content.Tag{tag}); err != nil {
			if rollback := feeds.DetachFrom(f, u); rollback != nil {
				s.log.Printf("Rolling back Miniflux subscription: %v", rollback)
			}
			return nil, err
		}
	}
	return object{"feed_id": f.ID}, nil
}

func (s *server) editFeed(u content.User, r *http.Request) (interface{}, error) {
	id, err := pathID(r, "feed")
	if err != nil {
		return nil, err
	}
	var input feedInput
	if err := decode(r, &input); err != nil {
		return nil, err
	}
	s.edits.Lock()
	defer s.edits.Unlock()
	l, err := s.loadLibrary(u)
	if err != nil {
		return nil, err
	}
	f := l.feeds[content.FeedID(id)]
	if f == nil {
		return nil, content.ErrNoContent
	}
	p := l.prefs.Feeds[f.ID]
	if input.URL != "" && input.URL != f.URL {
		return nil, badRequest("Changing a shared feed URL is unsupported.")
	}
	if input.Title != nil {
		if strings.TrimSpace(*input.Title) == "" {
			return nil, badRequest("The title is mandatory.")
		}
		p.Title = *input.Title
		f.Title = p.Title
	}
	if input.CategoryID != nil && *input.CategoryID != f.Category.ID {
		cat, ok := l.categories[*input.CategoryID]
		if !ok {
			return nil, badRequest("invalid category ID")
		}
		var old, new string
		if f.Category.ID != uncategorized {
			old = f.Category.Title
		}
		if cat.ID != uncategorized {
			new = cat.Title
		}
		if err := s.setTags(u, f, old, new); err != nil {
			return nil, err
		}
		p.CategoryID = cat.ID
		f.Category = cat
	}
	l.prefs.Feeds[f.ID] = p
	return f, l.save(s.db, u)
}

func (s *server) deleteFeed(u content.User, r *http.Request) (interface{}, error) {
	id, err := pathID(r, "feed")
	if err != nil {
		return nil, err
	}
	s.edits.Lock()
	defer s.edits.Unlock()
	l, err := s.loadLibrary(u)
	if err != nil {
		return nil, err
	}
	f := l.feeds[content.FeedID(id)]
	if f == nil {
		return nil, content.ErrNoContent
	}
	if err := s.unsubscribe(u, f.raw); err != nil {
		return nil, err
	}
	delete(l.prefs.Feeds, f.ID)
	return nil, l.save(s.db, u)
}

func (s *server) unsubscribe(u content.User, f content.Feed) error {
	feeds := s.service.FeedRepo()
	if err := feeds.SetUserTags(f, u, nil); err != nil {
		return err
	}
	if err := feeds.DetachFrom(f, u); err != nil {
		return err
	}
	users, err := feeds.Users(f)
	if err == nil && len(users) == 0 {
		s.manager.RemoveFeed(f)
	}
	return err
}
