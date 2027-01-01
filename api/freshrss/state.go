package freshrss

import (
	"net/http"
	"time"

	"github.com/urandom/readeef/content"
)

func (s *server) editTag(u content.User, r *http.Request) (interface{}, error) {
	ids, err := articleIDs(r.Form["i"])
	if err != nil {
		return nil, err
	}
	// Validate the entire batch before making any changes.
	changes := make(map[string]bool)
	for _, key := range []string{"a", "r"} {
		for _, tag := range r.Form[key] {
			switch tag {
			case read, starred:
				changes[tag] = key == "a"
			case unread:
				changes[read] = key == "r"
			case statePrefix + "tracking-kept-unread", statePrefix + "broadcast", statePrefix + "like":
				// Auxiliary Google Reader states sent alongside read/starred.
			default:
				return nil, errBadRequest
			}
		}
	}
	if len(changes) == 0 {
		return nil, errBadRequest
	}
	articles := s.service.ArticleRepo()
	filters := content.Filters(content.GetUserFilters(u))
	for len(ids) > 0 {
		n := s.batchLimit()
		if n > len(ids) {
			n = len(ids)
		}
		opts := []content.QueryOpt{content.IDs(ids[:n]), filters}
		if value, ok := changes[read]; ok {
			if err := articles.Read(value, u, opts...); err != nil {
				return nil, err
			}
		}
		if value, ok := changes[starred]; ok {
			if err := articles.Favor(value, u, opts...); err != nil {
				return nil, err
			}
		}
		ids = ids[n:]
	}
	return "OK", nil
}

func (s *server) markRead(u content.User, r *http.Request) (interface{}, error) {
	opts, err := s.scope(u, r.Form.Get("s"))
	if err != nil {
		return nil, err
	}
	ts, err := number(r.Form, "ts", 0)
	if err != nil {
		return nil, err
	}
	if ts > 0 {
		// Reader timestamps are microseconds since the Unix epoch.
		before := time.Unix(ts/1000000, (ts%1000000)*1000).UTC()
		opts = append(opts, content.TimeRange(time.Time{}, before))
	}
	return "OK", s.service.ArticleRepo().Read(true, u, opts...)
}
