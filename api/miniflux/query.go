package miniflux

import (
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/go-chi/chi"
	"github.com/urandom/readeef/content"
)

func filters(u content.User) content.QueryOpt {
	return content.Filters(content.GetUserFilters(u))
}

// A nil slice is the entire library. A non-nil empty slice is a valid
// category with no matching feeds and must never reach an unscoped query.
func (l *library) scope(r *http.Request, q url.Values) ([]content.FeedID, error) {
	var categoryID int64
	for _, name := range []string{"category", "feed"} {
		raw := chi.URLParam(r, name+"ID")
		path := raw != ""
		if !path {
			if _, ok := q[name+"_id"]; !ok {
				continue
			}
			raw = q.Get(name + "_id")
		}
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			return nil, badRequest("invalid " + name + " ID")
		}
		if name == "category" {
			if _, ok := l.categories[id]; ok {
				categoryID = id
				continue
			}
		} else if f := l.feeds[content.FeedID(id)]; f != nil {
			if categoryID != 0 && categoryID != f.Category.ID {
				return []content.FeedID{}, nil
			}
			return []content.FeedID{f.ID}, nil
		}
		if path {
			return nil, content.ErrNoContent
		}
		return nil, badRequest("invalid " + name + " ID")
	}
	if categoryID != 0 {
		return l.feedIDs(categoryID), nil
	}
	return nil, nil
}

func (s *server) query(u content.User, l *library, r *http.Request, idsOnly bool) ([]content.QueryOpt, error) {
	q := r.URL.Query()
	if idsOnly {
		for key, v := range q {
			if key != "status" && key != "tags" && len(v) > 1 {
				return nil, badRequest("duplicate " + key)
			}
		}
	}
	feedIDs, err := l.scope(r, q)
	if err != nil {
		return nil, err
	}
	opts := []content.QueryOpt{filters(u)}
	if feedIDs != nil {
		opts = append(opts, content.FeedIDs(feedIDs))
	}
	var read, unread bool
	for _, v := range q["status"] {
		switch v {
		case "read":
			read = true
		case "unread":
			unread = true
		default:
			return nil, badRequest("invalid status")
		}
	}
	if read && !unread {
		opts = append(opts, content.ReadOnly)
	} else if !read && unread {
		opts = append(opts, content.UnreadOnly)
	}
	if _, ok := q["starred"]; ok {
		switch q.Get("starred") {
		case "true":
			opts = append(opts, content.FavoriteOnly)
		case "false":
			opts = append(opts, content.NonFavoriteOnly)
		default:
			if idsOnly {
				return nil, badRequest("invalid starred")
			}
		}
	}
	if term := q.Get("search"); term != "" {
		opts = append(opts, content.SearchTerm(term))
	}

	limit, err := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	if offset < 0 {
		offset = 0
	}
	order, direction := q.Get("order"), q.Get("direction")
	if idsOnly {
		if limit <= 0 || limit > 10000 {
			limit = 10000
		}
		if order == "" {
			order = "id"
		}
		if direction == "" {
			direction = "desc"
		}
	} else {
		switch {
		case err != nil || limit < 0:
			limit = 100
		case limit == 0:
			limit = 1000
		case limit > 1000:
			return nil, badRequest("invalid limit")
		}
		if s.limit > 0 && limit > s.limit {
			limit = s.limit
		}
	}
	dir := content.AscendingOrder
	switch direction {
	case "", "asc":
	case "desc":
		dir = content.DescendingOrder
	default:
		return nil, badRequest("invalid direction")
	}
	field := content.SortByDate
	switch order {
	case "", "published_at", "created_at":
	case "id", "author":
		field = content.SortByID
	case "changed_at":
		field = content.SortByChange
	case "title":
		field = content.SortByTitle
	case "status":
		field = content.SortByStatus
	default:
		return nil, badRequest("invalid order")
	}
	opts = append(opts, content.Paging(limit, offset), content.Sorting(field, dir))

	var beforeID, afterID content.ArticleID
	var before, after, changedBefore, changedAfter time.Time
	for _, key := range []string{"before_entry_id", "after_entry_id", "before", "after", "published_before", "published_after", "changed_before", "changed_after"} {
		if _, ok := q[key]; !ok {
			continue
		}
		n, err := strconv.ParseInt(q.Get(key), 10, 64)
		isID := key == "before_entry_id" || key == "after_entry_id"
		if err != nil || n < 0 || (isID && n == 0) {
			if idsOnly {
				return nil, badRequest("invalid " + key)
			}
			continue
		}
		if !isID && n > 253402300799 {
			return nil, badRequest("invalid timestamp")
		}
		switch key {
		case "before_entry_id":
			beforeID = content.ArticleID(n)
		case "after_entry_id":
			afterID = content.ArticleID(n)
		case "before", "published_before":
			before = time.Unix(n, 0).UTC()
		case "after", "published_after":
			after = time.Unix(n, 0).UTC()
		case "changed_before":
			changedBefore = time.Unix(n, 0).UTC()
		case "changed_after":
			changedAfter = time.Unix(n, 0).UTC()
		}
	}
	if (feedIDs != nil && len(feedIDs) == 0) || len(q["tags"]) > 0 {
		return nil, nil
	}
	return append(opts, content.IDRange(afterID, beforeID), content.TimeRange(after, before),
		content.Changes(changedAfter, changedBefore)), nil
}
