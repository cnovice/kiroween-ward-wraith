package web

// feed.go — the commentary feed the live page shows next to the manor.
//
// The Hub coalesces map frames (only the latest world state matters), but
// commentary lines are distinct utterances the audience is owed, in order. So
// commentary does not ride the Hub: the serve driver delivers lines through the
// commentary Pipeline (which holds them while the whistle is down and drains
// them in order on resume, Req 9.4), and the Pipeline's sink appends them here.
// The page fetches GET /commentary?after=N to pick up lines it has not shown.
//
// Because the Pipeline withholds lines during a whistle, the feed simply does
// not grow while play is frozen; after the ruling the held lines land in the
// feed in their original order, followed by live commentary.

import (
	"encoding/json"
	"net/http"
	"strconv"
	"sync"
)

// feedCapacity bounds how many recent lines the feed keeps. Older lines are
// dropped from the front; a page that fell that far behind simply resumes from
// the oldest kept line.
const feedCapacity = 300

// FeedLine is one delivered commentary line as the page shows it. Themed and
// Real travel together (steering): the page prints the themed line and reveals
// the real security meaning on hover.
type FeedLine struct {
	// Seq is assigned by the feed, 1-based and strictly increasing, so a page
	// can ask for "everything after the last line I showed".
	Seq    int    `json:"seq"`
	Role   string `json:"role"`
	Night  int    `json:"night"`
	Turn   int    `json:"turn"`
	Themed string `json:"themed"`
	Real   string `json:"real"`
}

// Feed is an append-only, bounded log of delivered commentary lines. It is safe
// for concurrent use: the serve driver appends while HTTP handlers read.
type Feed struct {
	mu    sync.Mutex
	lines []FeedLine
	next  int
}

// NewFeed builds an empty feed.
func NewFeed() *Feed { return &Feed{next: 1} }

// Append stores a line, assigning its Seq, and returns the stored line.
func (f *Feed) Append(l FeedLine) FeedLine {
	f.mu.Lock()
	defer f.mu.Unlock()
	l.Seq = f.next
	f.next++
	f.lines = append(f.lines, l)
	if len(f.lines) > feedCapacity {
		f.lines = append([]FeedLine(nil), f.lines[len(f.lines)-feedCapacity:]...)
	}
	return l
}

// Since returns the stored lines with Seq greater than after, oldest first.
func (f *Feed) Since(after int) []FeedLine {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []FeedLine{}
	for _, l := range f.lines {
		if l.Seq > after {
			out = append(out, l)
		}
	}
	return out
}

// WithFeed overrides the server's commentary feed. The serve driver builds the
// feed first so its Pipeline sink can append to it. Passing nil keeps the
// default empty feed.
func WithFeed(f *Feed) Option {
	return func(s *Server) {
		if f != nil {
			s.feed = f
		}
	}
}

// Feed returns the server's commentary feed. It is never nil after New.
func (s *Server) Feed() *Feed { return s.feed }

// handleCommentary serves GET /commentary?after=N: the delivered lines newer
// than N as a JSON array (empty when there are none).
func (s *Server) handleCommentary(w http.ResponseWriter, r *http.Request) {
	after, _ := strconv.Atoi(r.URL.Query().Get("after"))
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err := json.NewEncoder(w).Encode(s.feed.Since(after)); err != nil {
		http.Error(w, "web: encode commentary", http.StatusInternalServerError)
	}
}
