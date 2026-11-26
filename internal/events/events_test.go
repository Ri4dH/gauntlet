package events

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func mustNew(t *testing.T, meta Meta, actor string, p Payload) Event {
	t.Helper()
	e, err := New(meta, actor, p)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

var meta = Meta{SeasonID: "s1", Generation: 1, Round: 1}

func storeFactories(t *testing.T) map[string]func() Store {
	return map[string]func() Store{
		"mem": func() Store { return NewMemStore() },
		"sqlite": func() Store {
			s, err := OpenSQLite(filepath.Join(t.TempDir(), "events.db"))
			if err != nil {
				t.Fatal(err)
			}
			return s
		},
	}
}

func TestStoreConformance(t *testing.T) {
	for name, open := range storeFactories(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s := open()
			defer s.Close()

			got, err := s.Append(ctx,
				mustNew(t, meta, ActorSystem, RoundStarted{Round: 1}),
				mustNew(t, meta, AgentActor("a1"), BidSubmitted{TicketID: "T01", AgentID: "a1", Price: 100, Confidence: 0.5, EstTokens: 10}),
			)
			if err != nil {
				t.Fatal(err)
			}
			if got[0].Seq != 1 || got[1].Seq != 2 || got[0].ID == "" || got[0].TS.IsZero() {
				t.Fatalf("seq/id/ts not assigned: %+v", got)
			}

			// A batch with one invalid event appends nothing.
			bad := Event{Type: "Transfer", Actor: ActorSystem, Payload: json.RawMessage(`{"from":"a","to":"a","amount":1,"reason":"x","ref":""}`)}
			if _, err := s.Append(ctx, mustNew(t, meta, ActorSystem, RoundEnded{Round: 1}), bad); err == nil {
				t.Fatal("invalid batch accepted")
			}
			unknown := Event{Type: "Nope", Actor: ActorSystem, Payload: json.RawMessage(`{}`)}
			if _, err := s.Append(ctx, unknown); err == nil {
				t.Fatal("unknown type accepted")
			}
			extra := Event{Type: "RoundEnded", Actor: ActorSystem, Payload: json.RawMessage(`{"round":1,"bogus":2}`)}
			if _, err := s.Append(ctx, extra); err == nil {
				t.Fatal("unknown payload field accepted")
			}
			badActor := mustNew(t, meta, "agent:../x", RoundEnded{Round: 1})
			if _, err := s.Append(ctx, badActor); err == nil {
				t.Fatal("invalid actor accepted")
			}
			if last, _ := s.LastSeq(ctx); last != 2 {
				t.Fatalf("LastSeq = %d after rejected batches, want 2", last)
			}

			evs, err := s.ReadFrom(ctx, 2, 10)
			if err != nil || len(evs) != 1 || evs[0].Type != "BidSubmitted" {
				t.Fatalf("ReadFrom(2) = %+v, %v", evs, err)
			}
			p, err := evs[0].Decode()
			if err != nil || p.(*BidSubmitted).Price != 100 {
				t.Fatalf("decode = %+v, %v", p, err)
			}
		})
	}
}

func TestSubscribeBacklogThenLive(t *testing.T) {
	for name, open := range storeFactories(t) {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			s := open()
			defer s.Close()
			for i := 1; i <= 300; i++ {
				if _, err := s.Append(ctx, mustNew(t, meta, ActorSystem, RoundStarted{Round: i})); err != nil {
					t.Fatal(err)
				}
			}
			sub := s.Subscribe(ctx, 251)
			var wg sync.WaitGroup
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 301; i <= 320; i++ {
					if _, err := s.Append(ctx, mustNew(t, meta, ActorSystem, RoundStarted{Round: i})); err != nil {
						t.Error(err)
					}
				}
			}()
			want := int64(251)
			for want <= 320 {
				select {
				case e, ok := <-sub:
					if !ok {
						t.Fatal("subscription closed early")
					}
					if e.Seq != want {
						t.Fatalf("got seq %d, want %d (gap or duplicate)", e.Seq, want)
					}
					want++
				case <-ctx.Done():
					t.Fatalf("timed out at seq %d", want)
				}
			}
			wg.Wait()
		})
	}
}

func TestHashIgnoresVolatileFieldsAndOtherSeasons(t *testing.T) {
	ctx := context.Background()
	build := func(duration int64, otherSeason bool) string {
		s := NewMemStore()
		evs := []Event{
			mustNew(t, meta, ActorSystem, GateRun{AttemptID: "a", Passed: true, DurationMS: duration}),
			mustNew(t, meta, ActorSystem, RoundEnded{Round: 1}),
		}
		if otherSeason {
			evs = append(evs, mustNew(t, Meta{SeasonID: "s2"}, ActorSystem, RoundEnded{Round: 9}))
		}
		if _, err := s.Append(ctx, evs...); err != nil {
			t.Fatal(err)
		}
		h, err := s.Hash(ctx, "s1")
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	a, b, c := build(10, false), build(99999, true), build(10, false)
	if a != b || a != c {
		t.Fatalf("hash changed with duration/other season: %s %s %s", a, b, c)
	}

	s := NewMemStore()
	if _, err := s.Append(ctx, mustNew(t, meta, ActorSystem, GateRun{AttemptID: "a", Passed: false})); err != nil {
		t.Fatal(err)
	}
	if h, _ := s.Hash(ctx, "s1"); h == a {
		t.Fatal("hash ignores real payload changes")
	}
}

func TestSQLiteAndMemHashAgree(t *testing.T) {
	ctx := context.Background()
	f := storeFactories(t)
	var hashes []string
	for _, name := range []string{"mem", "sqlite"} {
		s := f[name]()
		_, err := s.Append(ctx,
			mustNew(t, meta, ActorSystem, AuctionResolved{TicketID: "T1", WinnerIDs: []string{"a"}, EffectivePrices: map[string]float64{"b": 2.5, "a": 1.25}}),
			mustNew(t, meta, ActorSystem, Transfer{From: "mint", To: "client", Amount: 5, Reason: "mint"}),
		)
		if err != nil {
			t.Fatal(err)
		}
		h, err := s.Hash(ctx, "s1")
		if err != nil {
			t.Fatal(err)
		}
		hashes = append(hashes, h)
		s.Close()
	}
	if hashes[0] != hashes[1] {
		t.Fatalf("mem and sqlite hashes differ: %v", hashes)
	}
}

func TestCanonicalPayloadStripsNestedVolatileKeys(t *testing.T) {
	got, err := CanonicalPayload(json.RawMessage(`{"b":1,"a":{"ts":"x","wall_ms":3,"keep":1.50},"duration_ms":4}`))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `{"a":{"keep":1.50},"b":1}` {
		t.Fatalf("canonical = %s", got)
	}
}

func TestRegistryMatchesEventTypes(t *testing.T) {
	for _, name := range Types() {
		if got := registry[name]().EventType(); got != name {
			t.Errorf("registry[%q] builds a payload of type %q", name, got)
		}
	}
	if len(Types()) < 48 {
		t.Errorf("only %d event types registered", len(Types()))
	}
}

func TestBufferFlushIsAtomicAndOrdered(t *testing.T) {
	ctx := context.Background()
	b := NewBuffer(meta)
	for i := 1; i <= 3; i++ {
		if err := b.Record(ctx, ActorSystem, RoundStarted{Round: i}); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.Record(ctx, ActorSystem, AttemptFailed{AttemptID: "x", Reason: "bogus"}); err == nil ||
		!strings.Contains(err.Error(), "reason") {
		t.Fatalf("buffer accepted invalid payload: %v", err)
	}
	s := NewMemStore()
	evs, err := b.Flush(ctx, s)
	if err != nil || len(evs) != 3 || evs[2].Seq != 3 || b.Len() != 0 {
		t.Fatalf("flush = %d events, %v", len(evs), err)
	}
}
