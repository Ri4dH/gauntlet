package events

import (
	"context"
	"encoding/json"
	"testing"
)

func TestRouterSendsContextEventsToTheirBuffer(t *testing.T) {
	ctx := context.Background()
	store := NewMemStore()
	var seen []string
	obs := Observe(store, func(e Event) { seen = append(seen, e.Type) })
	meta := Meta{SeasonID: "s", Generation: 1, Round: 2}
	r := &Router{Default: NewWriter(obs, meta)}

	buf := NewBuffer(meta)
	actx := WithRecorder(ctx, buf)
	if err := r.Record(actx, ActorSystem, RoundEnded{Round: 2}); err != nil {
		t.Fatal(err)
	}
	if err := r.Record(ctx, ActorSystem, RoundStarted{Round: 2}); err != nil {
		t.Fatal(err)
	}
	if buf.Len() != 1 || len(seen) != 1 || seen[0] != "RoundStarted" {
		t.Fatalf("buffer %d, store saw %v", buf.Len(), seen)
	}
	if _, err := buf.Flush(ctx, obs); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 || seen[1] != "RoundEnded" {
		t.Fatalf("after flush the store saw %v", seen)
	}
}

func TestSeasonIDIsExcludedFromHashes(t *testing.T) {
	a, _ := CanonicalPayload(json.RawMessage(`{"season_id":"run-1","seed":1}`))
	b, _ := CanonicalPayload(json.RawMessage(`{"season_id":"run-2","seed":1}`))
	if string(a) != string(b) {
		t.Fatalf("%s != %s", a, b)
	}
}
