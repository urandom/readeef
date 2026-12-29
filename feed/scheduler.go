package feed

import (
	"bytes"
	"context"
	"crypto/md5"
	"io"
	"io/ioutil"
	"net/http"
	"strconv"
	"time"

	"github.com/urandom/readeef/content"
	"github.com/urandom/readeef/log"
	"github.com/urandom/readeef/parser"
	"github.com/urandom/readeef/pool"
)

type Scheduler struct {
	ops    chan feedOp
	done   chan struct{}
	client *http.Client
	log    log.Log
}

type UpdateData struct {
	Feed    parser.Feed
	message string
}

func NewScheduler(log log.Log) Scheduler {
	return Scheduler{
		ops:    make(chan feedOp),
		done:   make(chan struct{}),
		client: &http.Client{Timeout: 30 * time.Second},
		log:    log,
	}
}

type feedOp func(feedMap)
type feedMap map[content.FeedID]schedulePayload

type schedulePayload struct {
	feed       content.Feed
	update     time.Duration
	updateData chan UpdateData
	refresh    chan struct{}
	cancel     context.CancelFunc
}

// Refresh wakes the existing workers, coalescing repeated requests per feed.
func (s Scheduler) Refresh(ids []content.FeedID) {
	op := func(feeds feedMap) {
		for _, id := range ids {
			select {
			case feeds[id].refresh <- struct{}{}:
			default:
			}
		}
	}
	select {
	case s.ops <- op:
	case <-s.done:
	}
}

// Unschedule removes the worker before a replacement can register the same ID.
func (s Scheduler) Unschedule(f content.Feed) {
	select {
	case s.ops <- func(feeds feedMap) {
		if p, ok := feeds[f.ID]; ok && p.feed.Link == f.Link {
			delete(feeds, f.ID)
			p.cancel()
		}
	}:
	case <-s.done:
	}
}

// Fetch downloads a feed once without changing its periodic schedule.
func (s Scheduler) Fetch(f content.Feed) (parser.Feed, error) {
	data, _ := s.downloadFeed(context.Background(), f, nil)
	if data.IsErr() {
		return parser.Feed{}, data
	}
	return data.Feed, nil
}

func (s Scheduler) ScheduleFeed(ctx context.Context, feed content.Feed, update time.Duration) <-chan UpdateData {
	ret := make(chan UpdateData)

	op := func(feedMap feedMap) {
		if _, ok := feedMap[feed.ID]; ok {
			close(ret)
			return
		}

		ctx, cancel := context.WithCancel(ctx)
		payload := schedulePayload{
			cancel:     cancel,
			feed:       feed,
			update:     update,
			updateData: ret,
			refresh:    make(chan struct{}, 1),
		}
		feedMap[feed.ID] = payload

		go s.updateFeed(ctx, payload)
	}

	select {
	case s.ops <- op:
	case <-s.done:
		close(ret)
	}
	return ret
}

func (s Scheduler) updateFeed(ctx context.Context, payload schedulePayload) {
	feed := payload.feed
	defer func() {
		select {
		case s.ops <- func(feeds feedMap) {
			if feeds[feed.ID].refresh == payload.refresh {
				delete(feeds, feed.ID)
			}
		}:
		case <-s.done:
		}
		payload.cancel()
		close(payload.updateData)
	}()

	var contentHash []byte
	for ctx.Err() == nil {
		now := time.Now()
		if len(contentHash) == 0 || (!feed.SkipHours[now.Hour()] && !feed.SkipDays[now.Weekday().String()]) {
			var data UpdateData
			data, contentHash = s.downloadFeed(ctx, feed, contentHash)
			if ctx.Err() != nil {
				return
			}
			if data.isUpdated() || data.IsErr() {
				select {
				case payload.updateData <- data:
				case <-ctx.Done():
					return
				case <-s.done:
					return
				}
			}
		}

		timer := time.NewTimer(payload.update)
		select {
		case <-timer.C:
		case <-payload.refresh:
			timer.Stop()
		case <-ctx.Done():
			timer.Stop()
			return
		case <-s.done:
			timer.Stop()
			return
		}
	}
}

func (s Scheduler) downloadFeed(ctx context.Context, feed content.Feed, contentHash []byte) (UpdateData, []byte) {

	s.log.Infof("Downloading content for feed %s", feed)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, feed.Link, nil)
	if err != nil {
		return UpdateData{message: err.Error()}, contentHash
	}
	resp, err := s.client.Do(req)

	if err != nil {
		return UpdateData{message: err.Error()}, contentHash
	} else if resp.StatusCode != http.StatusOK {
		io.Copy(ioutil.Discard, resp.Body)
		resp.Body.Close()

		return UpdateData{message: "HTTP Status: " + strconv.Itoa(resp.StatusCode)}, contentHash
	} else {
		defer resp.Body.Close()

		buf := pool.Buffer.Get()
		defer pool.Buffer.Put(buf)

		if _, err := buf.ReadFrom(resp.Body); err == nil {
			hash := md5.Sum(buf.Bytes())
			if bytes.Equal(contentHash, hash[:]) {
				return UpdateData{}, contentHash
			}

			contentHash = hash[:]
			if pf, err := parser.ParseFeed(buf.Bytes(), parser.ParseRss2, parser.ParseAtom, parser.ParseRss1); err == nil {
				return UpdateData{Feed: pf}, contentHash
			} else {
				return UpdateData{message: err.Error()}, contentHash
			}
		} else {
			return UpdateData{message: err.Error()}, contentHash
		}
	}
}

func (u UpdateData) isUpdated() bool {
	return len(u.Feed.Articles) > 0 && !u.IsErr()
}

func (u UpdateData) IsErr() bool {
	return u.message != ""
}

func (u UpdateData) Error() string {
	return u.message
}

func (s Scheduler) Start(ctx context.Context) {
	defer close(s.done)
	feedMap := feedMap{}

	for {
		select {
		case op := <-s.ops:
			op(feedMap)
		case <-ctx.Done():
			return
		}
	}
}
