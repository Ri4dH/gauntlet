package proj

import (
	"context"
	"time"

	"gauntlet/internal/events"
)

// Follow applies every event of store to s, live, until ctx ends. It
// resubscribes after the last applied event if the subscription drops.
func Follow(ctx context.Context, store events.Store, s *State) {
	for ctx.Err() == nil {
		for e := range store.Subscribe(ctx, s.LastSeq()+1) {
			s.Apply(e)
		}
		select {
		case <-ctx.Done():
		case <-time.After(200 * time.Millisecond):
		}
	}
}
