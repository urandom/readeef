package miniflux

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"

	"github.com/boltdb/bolt"
	"github.com/urandom/readeef/content"
)

const uncategorized = 1

func libraryKey(u content.User) (bucket, key []byte) {
	if u.AccountID == "" {
		// Only accounts created before schema version 5 use this bucket.
		return []byte("miniflux-libraries"), []byte(u.Login)
	}
	return []byte("miniflux-account-libraries"), []byte(u.AccountID)
}

// Tags only exist while assigned to a feed. Keep Miniflux category IDs,
// empty categories and per-user feed overrides separate from shared feeds.
type preferences struct {
	NextID int64
	Titles map[int64]string
	Feeds  map[content.FeedID]feedPreference
}

type feedPreference struct {
	Title      string
	CategoryID int64
}

type category struct {
	ID          int64  `json:"id"`
	UserID      int64  `json:"user_id"`
	Title       string `json:"title"`
	Hidden      bool   `json:"hide_globally"`
	FeedCount   *int   `json:"feed_count,omitempty"`
	TotalUnread *int64 `json:"total_unread,omitempty"`
}

type library struct {
	prefs      preferences
	feeds      map[content.FeedID]*feed
	categories map[int64]category
}

func (l *library) save(db *bolt.DB, u content.User) error {
	bucket, key := libraryKey(u)
	return db.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(bucket)
		if err != nil {
			return err
		}
		return putJSON(b, key, l.prefs)
	})
}

// Serialize category allocation and preference updates, including first
// discovery of tags created in the native UI.
func (s *server) library(u content.User) (*library, error) {
	s.edits.Lock()
	defer s.edits.Unlock()
	return s.loadLibrary(u)
}

func (s *server) loadLibrary(u content.User) (*library, error) {
	l := &library{
		prefs: preferences{NextID: uncategorized, Titles: map[int64]string{}, Feeds: map[content.FeedID]feedPreference{}},
		feeds: map[content.FeedID]*feed{}, categories: map[int64]category{},
	}
	bucket, key := libraryKey(u)
	if err := s.db.View(func(tx *bolt.Tx) error {
		if b := tx.Bucket(bucket); b != nil {
			if data := b.Get(key); data != nil {
				return json.Unmarshal(data, &l.prefs)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	uid := userID(u)
	l.categories[uncategorized] = category{ID: uncategorized, UserID: uid, Title: "Uncategorized"}
	ids := make(map[string]int64)
	for id, title := range l.prefs.Titles {
		l.categories[id] = category{ID: id, UserID: uid, Title: title}
		ids[title] = id
	}
	feeds, err := s.service.FeedRepo().ForUser(u)
	if err != nil {
		return nil, err
	}
	for _, f := range feeds {
		l.feeds[f.ID] = newFeed(f, l.categories[uncategorized], l.prefs.Feeds[f.ID].Title)
	}

	tags := s.service.TagRepo()
	all, err := tags.ForUser(u)
	if err != nil {
		return nil, err
	}
	sort.Slice(all, func(i, j int) bool { return all[i].ID < all[j].ID })
	start := l.prefs.NextID
	for _, tag := range all {
		feedIDs, err := tags.FeedIDs(tag, u)
		if err != nil {
			return nil, err
		}
		id, ok := ids[tag.String()]
		if !ok {
			l.prefs.NextID++
			id = l.prefs.NextID
			l.prefs.Titles[id] = tag.String()
			l.categories[id] = category{ID: id, UserID: uid, Title: tag.String()}
		}
		for _, fid := range feedIDs {
			f := l.feeds[fid]
			if f == nil {
				continue
			}
			f.tags = append(f.tags, tag)
			// Prefer an explicit move. Otherwise use the oldest tag.
			preferred := l.prefs.Feeds[fid].CategoryID
			if preferred == id || (preferred != uncategorized && f.Category.ID == uncategorized) {
				f.Category = l.categories[id]
			}
		}
	}
	if start != l.prefs.NextID {
		if err := l.save(s.db, u); err != nil {
			return nil, err
		}
	}
	return l, nil
}

func (l *library) feedIDs(categoryID int64) []content.FeedID {
	ids := []content.FeedID{}
	for id, f := range l.feeds {
		if f.Category.ID == categoryID {
			ids = append(ids, id)
		}
	}
	return ids
}

func (s *server) categories(u content.User, r *http.Request) (interface{}, error) {
	l, err := s.library(u)
	if err != nil {
		return nil, err
	}
	list := make([]category, 0, len(l.categories))
	for _, c := range l.categories {
		if r.URL.Query().Get("counts") == "true" {
			ids := l.feedIDs(c.ID)
			n := len(ids)
			var unread int64
			if n > 0 {
				unread, err = s.service.ArticleRepo().Count(u, content.FeedIDs(ids), content.UnreadOnly, filters(u))
				if err != nil {
					return nil, err
				}
			}
			c.FeedCount, c.TotalUnread = &n, &unread
		}
		list = append(list, c)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Title < list[j].Title })
	return list, nil
}

func (s *server) saveCategory(u content.User, r *http.Request) (interface{}, error) {
	var input struct{ Title string }
	if err := decode(r, &input); err != nil {
		return nil, err
	}
	title := strings.TrimSpace(input.Title)
	if title == "" {
		return nil, badRequest("The title is mandatory.")
	}
	s.edits.Lock()
	defer s.edits.Unlock()
	l, err := s.loadLibrary(u)
	if err != nil {
		return nil, err
	}
	var id int64
	if r.Method == "PUT" {
		id, err = pathID(r, "category")
		if err != nil {
			return nil, err
		}
		if _, ok := l.categories[id]; !ok {
			return nil, content.ErrNoContent
		}
		if id == uncategorized {
			return nil, badRequest("The default category cannot be renamed.")
		}
	}
	for _, c := range l.categories {
		if c.ID != id && strings.EqualFold(c.Title, title) {
			return nil, badRequest("This category already exists.")
		}
	}
	if id == 0 {
		l.prefs.NextID++
		id = l.prefs.NextID
	} else {
		if err := s.replaceTag(u, l, l.categories[id].Title, title); err != nil {
			return nil, err
		}
		// Renaming can give the underlying tag a new, higher ID.
		for _, fid := range l.feedIDs(id) {
			p := l.prefs.Feeds[fid]
			p.CategoryID = id
			l.prefs.Feeds[fid] = p
		}
	}
	l.prefs.Titles[id] = title
	return category{ID: id, UserID: userID(u), Title: title}, l.save(s.db, u)
}

func (s *server) deleteCategory(u content.User, r *http.Request) (interface{}, error) {
	id, err := pathID(r, "category")
	if err != nil {
		return nil, err
	}
	if id == uncategorized {
		return nil, badRequest("The default category cannot be removed.")
	}
	s.edits.Lock()
	defer s.edits.Unlock()
	l, err := s.loadLibrary(u)
	if err != nil {
		return nil, err
	}
	c, ok := l.categories[id]
	if !ok {
		return nil, content.ErrNoContent
	}
	// Only unsubscribe feeds whose primary category is being deleted.
	for _, fid := range l.feedIDs(id) {
		if err := s.unsubscribe(u, l.feeds[fid].raw); err != nil {
			return nil, err
		}
		delete(l.prefs.Feeds, fid)
		delete(l.feeds, fid)
	}
	if err := s.replaceTag(u, l, c.Title, ""); err != nil {
		return nil, err
	}
	delete(l.prefs.Titles, id)
	return nil, l.save(s.db, u)
}

func (s *server) replaceTag(u content.User, l *library, old, new string) error {
	for _, f := range l.feeds {
		for _, tag := range f.tags {
			if tag.String() == old {
				if err := s.setTags(u, f, old, new); err != nil {
					return err
				}
				break
			}
		}
	}
	return nil
}

func (s *server) setTags(u content.User, f *feed, old, new string) error {
	var tags []*content.Tag
	for i, tag := range f.tags {
		if tag.String() != old && tag.String() != new {
			tags = append(tags, &f.tags[i])
		}
	}
	if new != "" {
		tags = append(tags, &content.Tag{Value: content.TagValue(new)})
	}
	return s.service.FeedRepo().SetUserTags(f.raw, u, tags)
}
