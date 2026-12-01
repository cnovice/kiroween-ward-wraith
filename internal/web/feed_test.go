package web

import (
	"encoding/json"
	"testing"
)

// TestCommentaryFeedServesLinesAfterSeq asserts GET /commentary?after=N returns
// only the lines appended after N, oldest first, with feed-assigned Seqs.
func TestCommentaryFeedServesLinesAfterSeq(t *testing.T) {
	s := newTestServer(t)
	s.Feed().Append(FeedLine{Role: "narrator", Themed: "dusk", Real: "night starts"})
	s.Feed().Append(FeedLine{Role: "caster", Themed: "breach", Real: "room breached"})

	rec := get(t, s, "/commentary?after=1")
	var lines []FeedLine
	if err := json.Unmarshal(rec.Body.Bytes(), &lines); err != nil {
		t.Fatalf("decode /commentary: %v (%s)", err, rec.Body.String())
	}
	if len(lines) != 1 || lines[0].Seq != 2 || lines[0].Themed != "breach" {
		t.Fatalf("after=1 returned %+v, want only the second line", lines)
	}
}

// TestHubSubscribersCountsViewers asserts the Hub reports connected viewers,
// which the serve driver uses to decide whether a human is watching.
func TestHubSubscribersCountsViewers(t *testing.T) {
	h := NewHub()
	if h.Subscribers() != 0 {
		t.Fatal("new hub reports viewers")
	}
	_, unsub := h.Subscribe()
	if h.Subscribers() != 1 {
		t.Fatalf("Subscribers() = %d, want 1", h.Subscribers())
	}
	unsub()
	if h.Subscribers() != 0 {
		t.Fatalf("Subscribers() = %d after unsubscribe, want 0", h.Subscribers())
	}
}
