package freshrss

import (
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/urandom/readeef/content"
)

const itemPrefix = "tag:google.com,2005:reader/item/"

func (s *server) scope(u content.User, stream string) ([]content.QueryOpt, error) {
	opts := []content.QueryOpt{content.Filters(content.GetUserFilters(u))}
	switch stream {
	case readingList, "reading-list", mainStream:
	case starred, "starred":
		opts = append(opts, content.FavoriteOnly)
	case read, "read":
		opts = append(opts, content.ReadOnly)
	case unread, "unread":
		opts = append(opts, content.UnreadOnly)
	default:
		var ids []content.FeedID
		if strings.HasPrefix(stream, labelPrefix) {
			tag := content.Tag{Value: content.TagValue(strings.TrimPrefix(stream, labelPrefix))}
			if tag.Value == "" {
				return nil, errBadRequest
			}
			feeds, err := s.service.FeedRepo().ForTag(tag, u)
			if err != nil {
				return nil, err
			}
			// An empty FeedIDs option would target the entire reading list.
			if len(feeds) == 0 {
				return nil, content.ErrNoContent
			}
			for _, f := range feeds {
				ids = append(ids, f.ID)
			}
		} else {
			f, err := s.feed(u, stream)
			if err != nil {
				return nil, err
			}
			ids = []content.FeedID{f.ID}
		}
		opts = append(opts, content.FeedIDs(ids))
	}
	return opts, nil
}

func number(v url.Values, key string, fallback int64) (int64, error) {
	if v.Get(key) == "" {
		return fallback, nil
	}
	n, err := strconv.ParseInt(v.Get(key), 10, 64)
	if err != nil || n < 0 {
		return 0, errBadRequest
	}
	return n, nil
}

func order(v url.Values) content.QueryOpt {
	if v.Get("r") == "o" {
		return content.Sorting(content.SortByID, content.AscendingOrder)
	}
	return content.Sorting(content.SortByID, content.DescendingOrder)
}

func (s *server) query(u content.User, stream string, v url.Values) ([]content.QueryOpt, int, error) {
	if stream == "" {
		stream = readingList
	}
	opts, err := s.scope(u, stream)
	if err != nil {
		return nil, 0, err
	}
	for _, key := range []string{"it", "xt"} {
		for _, state := range v[key] {
			switch state {
			case read, unread:
				if (state == read) == (key == "it") {
					opts = append(opts, content.ReadOnly)
				} else {
					opts = append(opts, content.UnreadOnly)
				}
			case starred:
				if key == "it" {
					opts = append(opts, content.FavoriteOnly)
				} else {
					opts = append(opts, content.NonFavoriteOnly)
				}
			}
		}
	}

	n, err := number(v, "n", 20)
	if err != nil || n == 0 {
		return nil, 0, errBadRequest
	}
	if s.limit > 0 && n > int64(s.limit) {
		n = int64(s.limit)
	}
	if n > 100000 {
		return nil, 0, errBadRequest
	}
	cursor, err := number(v, "c", 0)
	if err != nil {
		return nil, 0, err
	}
	if cursor != 0 {
		if v.Get("r") == "o" {
			opts = append(opts, content.IDRange(content.ArticleID(cursor), 0))
		} else {
			opts = append(opts, content.IDRange(0, content.ArticleID(cursor)))
		}
	}
	ot, err := number(v, "ot", 0)
	if err != nil {
		return nil, 0, err
	}
	nt, err := number(v, "nt", 0)
	if err != nil {
		return nil, 0, err
	}
	// ot and nt are exclusive bounds in seconds. The snapshot cutoff
	// accepted by CrawlRange is inclusive and measured in microseconds.
	const micros = 1000000
	if ot > math.MaxInt64/micros || nt > math.MaxInt64/micros {
		return nil, 0, errBadRequest
	}
	var through int64
	if nt > 0 {
		through = nt*micros - 1
	}
	opts = append(opts, order(v), content.CrawlRange(ot*micros, through), content.Paging(int(n)+1, 0))
	return opts, int(n), nil
}

func (s *server) itemIDs(u content.User, r *http.Request) (interface{}, error) {
	opts, n, err := s.query(u, r.Form.Get("s"), r.Form)
	if err != nil {
		return nil, err
	}
	// A page of references must fit in one subsequent items/contents request.
	if n > s.batchLimit() {
		n = s.batchLimit()
		opts = append(opts, content.Paging(n+1, 0))
	}
	ids, err := s.service.ArticleRepo().IDs(u, opts...)
	if err != nil {
		return nil, err
	}
	resp := result{}
	if len(ids) > n {
		resp["continuation"] = fmt.Sprint(ids[n-1])
		ids = ids[:n]
	}
	refs := make([]result, len(ids))
	for i, id := range ids {
		refs[i] = result{"id": fmt.Sprint(id)}
	}
	resp["itemRefs"] = refs
	return resp, nil
}

func (s *server) contents(u content.User, r *http.Request) (interface{}, error) {
	stream := r.Form.Get("s")
	if parts := strings.SplitN(r.URL.Path, "/stream/contents/", 2); len(parts) == 2 && parts[1] != "" {
		stream = parts[1]
	}
	opts, n, err := s.query(u, stream, r.Form)
	if err != nil {
		return nil, err
	}
	return s.articles(u, opts, n)
}

// Clients post either decimal itemRefs or hexadecimal Reader item IDs.
func articleIDs(values []string) ([]content.ArticleID, error) {
	if len(values) == 0 {
		return nil, errBadRequest
	}
	ids := make([]content.ArticleID, len(values))
	for i, value := range values {
		base := 10
		if strings.HasPrefix(value, itemPrefix) || (len(value) == 16 && (value[0] == '0' || strings.ContainsAny(value, "abcdefABCDEF"))) {
			value = strings.TrimPrefix(value, itemPrefix)
			base = 16
		}
		id, err := strconv.ParseUint(value, base, 63)
		if err != nil || id == 0 {
			return nil, errBadRequest
		}
		ids[i] = content.ArticleID(id)
	}
	return ids, nil
}

// Leave room for the login and user filters in SQLite's parameter budget.
func (s *server) batchLimit() int {
	if s.limit > 0 && s.limit < 500 {
		return s.limit
	}
	return 500
}

func (s *server) items(u content.User, r *http.Request) (interface{}, error) {
	// Explicit ID lists have no continuation cursor. Reject oversized batches
	// instead of silently returning a partial result.
	if len(r.Form["i"]) > s.batchLimit() {
		return nil, errBadRequest
	}
	ids, err := articleIDs(r.Form["i"])
	if err != nil {
		return nil, err
	}
	opts := []content.QueryOpt{content.Filters(content.GetUserFilters(u)), content.IDs(ids), order(r.Form)}
	return s.articles(u, opts, len(ids))
}

func (s *server) articles(u content.User, opts []content.QueryOpt, n int) (result, error) {
	articles, err := s.service.ArticleRepo().ForUser(u, opts...)
	if err != nil {
		return nil, err
	}
	resp := result{"id": readingList, "updated": time.Now().Unix()}
	if len(articles) > n {
		resp["continuation"] = fmt.Sprint(articles[n-1].ID)
		articles = articles[:n]
	}
	items := make([]result, 0, len(articles))
	origins := make(map[content.FeedID]result)
	labels := make(map[content.FeedID][]string)
	for _, a := range s.processors.Process(articles) {
		if origins[a.FeedID] == nil {
			f, err := s.service.FeedRepo().Get(a.FeedID, u)
			if err != nil {
				return nil, err
			}
			tags, err := s.service.TagRepo().ForFeed(f, u)
			if err != nil {
				return nil, err
			}
			origins[f.ID] = result{"streamId": feedStream(f.ID), "title": f.Title, "htmlUrl": f.SiteLink}
			for _, tag := range tags {
				labels[f.ID] = append(labels[f.ID], labelPrefix+tag.String())
			}
		}
		categories := []string{readingList, mainStream}
		if a.Read {
			categories = append(categories, read)
		} else {
			categories = append(categories, unread)
		}
		if a.Favorite {
			categories = append(categories, starred)
		}
		links := []result{{"href": a.Link}}
		items = append(items, result{
			"id": fmt.Sprintf("%s%016x", itemPrefix, a.ID), "title": a.Title,
			"published": a.Date.Unix(), "updated": a.Date.Unix(),
			"crawlTimeMsec": fmt.Sprint(a.CrawledAt / 1000),
			"timestampUsec": fmt.Sprint(a.CrawledAt),
			"canonical":     links, "alternate": links, "summary": result{"content": a.Description},
			"categories": append(categories, labels[a.FeedID]...), "origin": origins[a.FeedID],
		})
	}
	resp["items"] = items
	return resp, nil
}
