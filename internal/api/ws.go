package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/coder/websocket"
)

const (
	wsWriteTimeout = 10 * time.Second
	wsPingEvery    = 30 * time.Second
)

// wsEvents streams the event log: the backlog from ?from=<seq> (default 1),
// then live events, one JSON event per text message. A client that
// reconnects with from=<last seq + 1> resumes without gaps or duplicates.
func (s *Server) wsEvents(w http.ResponseWriter, r *http.Request) {
	from := int64(1)
	if v := r.URL.Query().Get("from"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "from must be a non-negative sequence number")
			return
		}
		from = max(1, n)
	}
	src := s.source()
	if src == nil || src.Store == nil {
		writeError(w, http.StatusConflict, "no season is loaded")
		return
	}
	opts := &websocket.AcceptOptions{}
	if s.o.AuthToken != "" {
		// With a token every request is authenticated, so cross-origin
		// clients (a remote UI) are allowed; without one only same-origin.
		opts.InsecureSkipVerify = true
	}
	c, err := websocket.Accept(w, r, opts)
	if err != nil {
		return // Accept has written the error response
	}
	defer c.CloseNow()
	ctx := c.CloseRead(r.Context()) // the client sends nothing; reading detects closes
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	ping := time.NewTicker(wsPingEvery)
	defer ping.Stop()
	evs := src.Store.Subscribe(ctx, from)
	for {
		select {
		case <-ctx.Done():
			c.Close(websocket.StatusNormalClosure, "")
			return
		case <-ping.C:
			pctx, pcancel := context.WithTimeout(ctx, wsWriteTimeout)
			err := c.Ping(pctx)
			pcancel()
			if err != nil {
				return
			}
		case e, ok := <-evs:
			if !ok {
				c.Close(websocket.StatusGoingAway, "event stream ended")
				return
			}
			b, err := json.Marshal(e)
			if err != nil {
				return
			}
			wctx, wcancel := context.WithTimeout(ctx, wsWriteTimeout)
			err = c.Write(wctx, websocket.MessageText, b)
			wcancel()
			if err != nil {
				return
			}
		}
	}
}
