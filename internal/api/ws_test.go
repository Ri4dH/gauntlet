package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"gauntlet/internal/events"
)

func dialEvents(t *testing.T, ctx context.Context, srv *httptest.Server, query string, hdr http.Header) *websocket.Conn {
	t.Helper()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/events" + query
	c, resp, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		code := 0
		if resp != nil {
			code = resp.StatusCode
		}
		t.Fatalf("dial %s: %v (status %d)", query, err, code)
	}
	return c
}

func readEvent(t *testing.T, ctx context.Context, c *websocket.Conn) events.Event {
	t.Helper()
	rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	typ, b, err := c.Read(rctx)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if typ != websocket.MessageText {
		t.Fatalf("message type %v", typ)
	}
	var e events.Event
	if err := json.Unmarshal(b, &e); err != nil {
		t.Fatalf("event %s: %v", b, err)
	}
	return e
}

// TestWebSocketBacklogLiveAndResume is the WebSocket half of build step
// 10's acceptance: the backlog, then live events, and a reconnect with
// ?from=<last seq + 1> resumes with no gap and no duplicate.
func TestWebSocketBacklogLiveAndResume(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, store, w := newTestServer(t, Options{})
	srv := httptest.NewServer(s)
	defer srv.Close()
	last, _ := store.LastSeq(ctx)

	c := dialEvents(t, ctx, srv, "", nil)
	for want := int64(1); want <= last; want++ {
		if e := readEvent(t, ctx, c); e.Seq != want {
			t.Fatalf("backlog: got seq %d, want %d", e.Seq, want)
		}
	}
	// A live event arrives on the open connection.
	w.SetMeta(events.Meta{SeasonID: "season0-s1-evolution-001", Generation: 2})
	if err := w.Record(ctx, events.ActorSystem, events.GenerationStarted{Generation: 2, BaseCommit: "base", TicketIDs: []string{}}); err != nil {
		t.Fatal(err)
	}
	e := readEvent(t, ctx, c)
	if e.Seq != last+1 || e.Type != "GenerationStarted" {
		t.Fatalf("live event = %d %s", e.Seq, e.Type)
	}
	c.Close(websocket.StatusNormalClosure, "")

	// While disconnected, two more events are appended; resuming from
	// last+2 delivers exactly those, in order.
	for r := 1; r <= 2; r++ {
		if err := w.Record(ctx, events.ActorSystem, events.RoundStarted{Round: r}); err != nil {
			t.Fatal(err)
		}
	}
	c2 := dialEvents(t, ctx, srv, "?from="+itoa64(e.Seq+1), nil)
	defer c2.CloseNow()
	for i, want := range []int64{last + 2, last + 3} {
		got := readEvent(t, ctx, c2)
		if got.Seq != want || got.Type != "RoundStarted" {
			t.Fatalf("resumed event %d: seq %d %s, want %d", i, got.Seq, got.Type, want)
		}
	}
	if err := w.Record(ctx, events.ActorSystem, events.RoundEnded{Round: 2}); err != nil {
		t.Fatal(err)
	}
	if got := readEvent(t, ctx, c2); got.Seq != last+4 {
		t.Fatalf("live after resume: seq %d", got.Seq)
	}

	// from=0 means from the start; a negative or junk from is rejected.
	c3 := dialEvents(t, ctx, srv, "?from=0", nil)
	if got := readEvent(t, ctx, c3); got.Seq != 1 {
		t.Errorf("from=0 started at %d", got.Seq)
	}
	c3.CloseNow()
	for _, q := range []string{"?from=-1", "?from=abc"} {
		resp, err := http.Get(srv.URL + "/ws/events" + q)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 400 {
			t.Errorf("%s: %d", q, resp.StatusCode)
		}
	}
}

func TestWebSocketAuth(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, _, _ := newTestServer(t, Options{AuthToken: "tok-123"})
	srv := httptest.NewServer(s)
	defer srv.Close()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/events"
	if _, resp, err := websocket.Dial(ctx, url, nil); err == nil || resp == nil || resp.StatusCode != 401 {
		t.Fatalf("dial without a token should be refused with 401")
	}
	c := dialEvents(t, ctx, srv, "?access_token=tok-123", nil)
	if e := readEvent(t, ctx, c); e.Seq != 1 {
		t.Errorf("first event %d", e.Seq)
	}
	c.CloseNow()
	c = dialEvents(t, ctx, srv, "", http.Header{"Authorization": []string{"Bearer tok-123"}})
	c.CloseNow()
}

func itoa64(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}
