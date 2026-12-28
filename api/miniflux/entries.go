package miniflux

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi"
	"github.com/urandom/readeef/content"
	"github.com/urandom/readeef/content/extract"
)

func entryObject(a content.Article, f *feed) object {
	status := "unread"
	if a.Read {
		status = "read"
	}
	changed := a.Date
	if a.ChangedAt.Valid {
		changed = a.ChangedAt.Time
	}
	key := a.Link
	if a.Guid.Valid {
		key = a.Guid.String
	}
	return object{
		"id": a.ID, "feed_id": a.FeedID, "user_id": f.UserID, "feed": f,
		"status": status, "starred": a.Favorite, "hash": fmt.Sprintf("%x", sha256.Sum256([]byte(key))),
		"title": a.Title, "url": a.Link, "comments_url": "", "author": "", "language": "",
		"published_at": a.Date.UTC(), "created_at": a.Date.UTC(), "changed_at": changed.UTC(),
		"content": a.Description, "share_code": "", "reading_time": readingTime(a.Description),
		"tags": []string{}, "enclosures": []object{},
	}
}

func readingTime(text string) int { return (len(strings.Fields(text)) + 264) / 265 }

func (s *server) entries(u content.User, r *http.Request) (interface{}, error) {
	return s.listEntries(u, r, false)
}

func (s *server) entryIDs(u content.User, r *http.Request) (interface{}, error) {
	return s.listEntries(u, r, true)
}

func (s *server) listEntries(u content.User, r *http.Request, idsOnly bool) (interface{}, error) {
	l, err := s.library(u)
	if err != nil {
		return nil, err
	}
	opts, err := s.query(u, l, r, idsOnly)
	if err != nil {
		return nil, err
	}
	articles := s.service.ArticleRepo()
	var total int64
	if opts != nil {
		total, err = articles.Count(u, opts...)
		if err != nil {
			return nil, err
		}
	}
	if idsOnly {
		var ids []content.ArticleID
		if total > 0 {
			ids, err = articles.IDs(u, opts...)
			if err != nil {
				return nil, err
			}
		}
		if ids == nil {
			ids = []content.ArticleID{}
		}
		return object{"total": total, "entry_ids": ids}, nil
	}
	entries := []object{}
	if total > 0 {
		rows, err := articles.ForUser(u, opts...)
		if err != nil {
			return nil, err
		}
		for _, a := range s.processors.Process(rows) {
			if f := l.feeds[a.FeedID]; f != nil {
				entries = append(entries, entryObject(a, f))
			}
		}
	}
	return object{"total": total, "entries": entries}, nil
}

func (s *server) findArticle(u content.User, r *http.Request, opts ...content.QueryOpt) (content.Article, error) {
	id, err := pathID(r, "entry")
	if err != nil {
		return content.Article{}, err
	}
	opts = append(opts, filters(u), content.IDs([]content.ArticleID{content.ArticleID(id)}), content.Changes(time.Time{}, time.Time{}))
	rows, err := s.service.ArticleRepo().ForUser(u, opts...)
	if err != nil {
		return content.Article{}, err
	}
	if len(rows) == 0 {
		return content.Article{}, content.ErrNoContent
	}
	return rows[0], nil
}

func (s *server) entry(u content.User, r *http.Request) (interface{}, error) {
	l, err := s.library(u)
	if err != nil {
		return nil, err
	}
	ids, err := l.scope(r, nil)
	if err != nil {
		return nil, err
	}
	if ids != nil && len(ids) == 0 {
		return nil, content.ErrNoContent
	}
	a, err := s.findArticle(u, r, content.FeedIDs(ids))
	if err != nil {
		return nil, err
	}
	f := l.feeds[a.FeedID]
	if f == nil {
		return nil, content.ErrNoContent
	}
	rows := s.processors.Process([]content.Article{a})
	if len(rows) == 0 {
		return nil, content.ErrNoContent
	}
	return entryObject(rows[0], f), nil
}

func (s *server) fetchContent(u content.User, r *http.Request) (interface{}, error) {
	a, err := s.findArticle(u, r)
	if err != nil {
		return nil, err
	}
	e, err := extract.Get(a, s.service.ExtractRepo(), s.extractor, s.processors)
	if err != nil {
		return nil, err
	}
	return object{"content": e.Content, "reading_time": readingTime(e.Content)}, nil
}

func (s *server) toggleStar(u content.User, r *http.Request) (interface{}, error) {
	s.edits.Lock()
	defer s.edits.Unlock()
	a, err := s.findArticle(u, r)
	if err != nil {
		return nil, err
	}
	return nil, s.service.ArticleRepo().Favor(!a.Favorite, u, content.IDs([]content.ArticleID{a.ID}), filters(u), content.Changes(time.Time{}, time.Time{}))
}

func (s *server) updateEntries(u content.User, r *http.Request) (interface{}, error) {
	var input struct {
		IDs     []content.ArticleID `json:"entry_ids"`
		Status  *string             `json:"status"`
		Starred *bool               `json:"starred"`
	}
	if err := decode(r, &input); err != nil {
		return nil, err
	}
	if len(input.IDs) == 0 || (input.Status == nil && input.Starred == nil) {
		return nil, badRequest("Entry IDs and a status or starred flag are required.")
	}
	for _, id := range input.IDs {
		if id <= 0 {
			return nil, badRequest("invalid entry ID")
		}
	}
	if input.Status != nil && *input.Status != "read" && *input.Status != "unread" {
		return nil, badRequest("invalid status")
	}
	articles := s.service.ArticleRepo()
	// Bound the number of SQL parameters for large offline updates.
	for start := 0; start < len(input.IDs); start += 500 {
		end := start + 500
		if end > len(input.IDs) {
			end = len(input.IDs)
		}
		opts := []content.QueryOpt{filters(u), content.IDs(input.IDs[start:end]), content.Changes(time.Time{}, time.Time{})}
		if input.Status != nil {
			if err := articles.Read(*input.Status == "read", u, opts...); err != nil {
				return nil, err
			}
		}
		if input.Starred != nil {
			if err := articles.Favor(*input.Starred, u, opts...); err != nil {
				return nil, err
			}
		}
	}
	return nil, nil
}

func (s *server) markRead(u content.User, r *http.Request) (interface{}, error) {
	opts := []content.QueryOpt{filters(u), content.UnreadOnly, content.Changes(time.Time{}, time.Time{})}
	if chi.URLParam(r, "userID") != "" {
		id, err := pathID(r, "user")
		if err != nil {
			return nil, err
		}
		if id != userID(u) {
			return nil, apiError{403, "invalid user ID"}
		}
	} else {
		l, err := s.library(u)
		if err != nil {
			return nil, err
		}
		ids, err := l.scope(r, nil)
		if err != nil || len(ids) == 0 {
			return nil, err
		}
		opts = append(opts, content.FeedIDs(ids), content.TimeRange(time.Time{}, time.Now().UTC()))
	}
	return nil, s.service.ArticleRepo().Read(true, u, opts...)
}
