package freshrss

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/urandom/readeef/content"
)

const (
	labelPrefix = "user/-/label/"
	statePrefix = "user/-/state/com.google/"
	readingList = statePrefix + "reading-list"
	starred     = statePrefix + "starred"
	read        = statePrefix + "read"
	unread      = statePrefix + "unread"
	mainStream  = "user/-/state/org.freshrss/main"
)

func feedStream(id content.FeedID) string {
	return fmt.Sprintf("feed/%d", id)
}

func (s *server) tags(u content.User, _ *http.Request) (interface{}, error) {
	tags, err := s.service.TagRepo().ForUser(u)
	if err != nil {
		return nil, err
	}
	list := []result{{"id": starred}, {"id": readingList}, {"id": mainStream}}
	for _, tag := range tags {
		list = append(list, result{"id": labelPrefix + tag.String(), "type": "folder"})
	}
	return result{"tags": list}, nil
}

func (s *server) subscriptions(u content.User, _ *http.Request) (interface{}, error) {
	feeds, err := s.service.FeedRepo().ForUser(u)
	if err != nil {
		return nil, err
	}
	list := make([]result, 0, len(feeds))
	for _, f := range feeds {
		tags, err := s.service.TagRepo().ForFeed(f, u)
		if err != nil {
			return nil, err
		}
		categories := make([]result, 0, len(tags))
		for _, tag := range tags {
			categories = append(categories, result{"id": labelPrefix + tag.String(), "label": tag.Value})
		}
		list = append(list, result{
			"id": feedStream(f.ID), "title": f.Title, "categories": categories,
			"url": f.Link, "htmlUrl": f.SiteLink, "iconUrl": "",
		})
	}
	return result{"subscriptions": list}, nil
}

type count struct {
	ID     string `json:"id"`
	Count  int64  `json:"count"`
	Newest int64  `json:"newestItemTimestampUsec,string"`
}

func (c *count) add(other count) {
	c.Count += other.Count
	if c.Newest < other.Newest {
		c.Newest = other.Newest
	}
}

func (s *server) unreadCount(u content.User, _ *http.Request) (interface{}, error) {
	feeds, err := s.service.FeedRepo().ForUser(u)
	if err != nil {
		return nil, err
	}
	articles := s.service.ArticleRepo()
	total := count{ID: readingList}
	counts := make([]count, 0, len(feeds)+1)
	folders := make(map[string]*count)
	for _, f := range feeds {
		scope := content.FeedIDs([]content.FeedID{f.ID})
		filters := content.Filters(content.GetUserFilters(u))
		n, err := articles.Count(u, scope, filters, content.UnreadOnly)
		if err != nil {
			return nil, err
		}
		latest, err := articles.ForUser(u, scope, filters, content.Sorting(content.SortByDate, content.DescendingOrder), content.Paging(1, 0))
		if err != nil {
			return nil, err
		}
		c := count{ID: feedStream(f.ID), Count: n}
		if len(latest) > 0 {
			c.Newest = latest[0].Date.UnixNano() / 1000
		}
		counts = append(counts, c)
		total.add(c)
		tags, err := s.service.TagRepo().ForFeed(f, u)
		if err != nil {
			return nil, err
		}
		for _, tag := range tags {
			id := labelPrefix + tag.String()
			if folders[id] == nil {
				folders[id] = &count{ID: id}
			}
			folders[id].add(c)
		}
	}
	for _, c := range folders {
		counts = append(counts, *c)
	}
	return result{"max": total.Count, "unreadcounts": append(counts, total)}, nil
}

func (s *server) feed(u content.User, stream string) (content.Feed, error) {
	if !strings.HasPrefix(stream, "feed/") {
		return content.Feed{}, errBadRequest
	}
	key := strings.TrimPrefix(stream, "feed/")
	if id, err := strconv.ParseInt(key, 10, 64); err == nil && id > 0 {
		return s.service.FeedRepo().Get(content.FeedID(id), u)
	}
	if !validURL(key) {
		return content.Feed{}, errBadRequest
	}
	f, err := s.service.FeedRepo().FindByLink(key)
	if err != nil {
		return content.Feed{}, err
	}
	return s.service.FeedRepo().Get(f.ID, u)
}

func validURL(link string) bool {
	u, err := url.Parse(link)
	return err == nil && u.Hostname() != "" && (u.Scheme == "http" || u.Scheme == "https")
}

func (s *server) subscribe(u content.User, stream string) (content.Feed, error) {
	link := strings.TrimPrefix(stream, "feed/")
	if !validURL(link) {
		return content.Feed{}, errBadRequest
	}
	feeds := s.service.FeedRepo()
	f, err := feeds.FindByLink(link)
	if content.IsNoContent(err) {
		f, err = s.manager.AddFeedByLink(link)
	}
	if err != nil {
		return content.Feed{}, err
	}
	return f, feeds.AttachTo(f, u)
}

func (s *server) quickAdd(u content.User, r *http.Request) (interface{}, error) {
	f, err := s.subscribe(u, r.Form.Get("quickadd"))
	if err != nil {
		return result{"numResults": 0, "error": "Could not subscribe to feed"}, nil
	}
	return result{"numResults": 1, "query": f.Link, "streamId": feedStream(f.ID), "streamName": f.Title}, nil
}

func (s *server) editSubscription(u content.User, r *http.Request) (interface{}, error) {
	streams := r.Form["s"]
	ac := r.Form.Get("ac")
	add, remove := r.Form["a"], r.Form["r"]
	if len(streams) == 0 || !validFolders(add) || !validFolders(remove) || (ac == "edit" && len(add)+len(remove) == 0) {
		return nil, errBadRequest
	}
	for _, stream := range streams {
		var f content.Feed
		var err error
		switch ac {
		case "subscribe":
			f, err = s.subscribe(u, stream)
		case "edit", "unsubscribe":
			f, err = s.feed(u, stream)
		default:
			return nil, errBadRequest
		}
		if err != nil {
			return nil, err
		}
		if ac == "unsubscribe" {
			feeds := s.service.FeedRepo()
			// Feed tags belong to the user and feed, independent of the subscription.
			if err := feeds.SetUserTags(f, u, nil); err != nil {
				return nil, err
			}
			if err := feeds.DetachFrom(f, u); err != nil {
				return nil, err
			}
			users, err := feeds.Users(f)
			if err != nil {
				return nil, err
			}
			if len(users) == 0 {
				s.manager.RemoveFeed(f)
			}
		} else if len(add)+len(remove) > 0 {
			if err := s.changeFolders(u, f, add, remove); err != nil {
				return nil, err
			}
		}
	}
	return "OK", nil
}

func validFolders(values []string) bool {
	for _, v := range values {
		if !strings.HasPrefix(v, labelPrefix) || v == labelPrefix {
			return false
		}
	}
	return true
}

func (s *server) changeFolders(u content.User, f content.Feed, add, remove []string) error {
	tags, err := s.service.TagRepo().ForFeed(f, u)
	if err != nil {
		return err
	}
	folders := make(map[string]bool)
	for _, tag := range tags {
		folders[labelPrefix+tag.String()] = true
	}
	for _, name := range remove {
		delete(folders, name)
	}
	for _, name := range add {
		folders[name] = true
	}
	updated := make([]*content.Tag, 0, len(folders))
	for name := range folders {
		updated = append(updated, &content.Tag{Value: content.TagValue(strings.TrimPrefix(name, labelPrefix))})
	}
	return s.service.FeedRepo().SetUserTags(f, u, updated)
}

func (s *server) renameTag(u content.User, r *http.Request) (interface{}, error) {
	return s.updateFolders(u, []string{r.Form.Get("s")}, []string{r.Form.Get("dest")})
}

func (s *server) disableTag(u content.User, r *http.Request) (interface{}, error) {
	return s.updateFolders(u, r.Form["s"], nil)
}

func (s *server) updateFolders(u content.User, names, dest []string) (interface{}, error) {
	if len(names) == 0 || !validFolders(names) || !validFolders(dest) {
		return nil, errBadRequest
	}
	for _, name := range names {
		tag := content.Tag{Value: content.TagValue(strings.TrimPrefix(name, labelPrefix))}
		feeds, err := s.service.FeedRepo().ForTag(tag, u)
		if err != nil {
			return nil, err
		}
		for _, f := range feeds {
			if err := s.changeFolders(u, f, dest, []string{name}); err != nil {
				return nil, err
			}
		}
	}
	return "OK", nil
}
