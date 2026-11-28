package work

import (
	"context"
	"math/rand"
	"reflect"
	"sync"
	"testing"
	"time"
)

// TestTurnsOrderIsIndependentOfTiming runs participants with random delays;
// the order of exclusive calls must always be the same.
func TestTurnsOrderIsIndependentOfTiming(t *testing.T) {
	// calls[i] is how many exclusive calls participant i makes.
	calls := []int{2, 0, 1, 3}
	var want []string
	for run := 0; run < 20; run++ {
		rng := rand.New(rand.NewSource(int64(run)))
		delays := make([]time.Duration, 16)
		for i := range delays {
			delays[i] = time.Duration(rng.Intn(3)) * time.Millisecond
		}
		turns := NewTurns(len(calls), 2)
		var mu sync.Mutex
		var got []string
		var wg sync.WaitGroup
		for i, n := range calls {
			wg.Add(1)
			go func(i, n int) {
				defer wg.Done()
				p := turns.Participant(i)
				ctx := context.Background()
				if err := p.Start(ctx); err != nil {
					t.Error(err)
				}
				defer p.Done()
				for k := 0; k < n; k++ {
					time.Sleep(delays[(i*4+k)%len(delays)])
					err := p.Exclusive(ctx, func() error {
						mu.Lock()
						got = append(got, string(rune('A'+i))+string(rune('1'+k)))
						mu.Unlock()
						return nil
					})
					if err != nil {
						t.Error(err)
					}
				}
			}(i, n)
		}
		wg.Wait()
		if run == 0 {
			want = got
			if len(want) != 6 || want[0] != "A1" {
				t.Fatalf("order = %v", want)
			}
		} else if !reflect.DeepEqual(got, want) {
			t.Fatalf("run %d: order %v, want %v", run, got, want)
		}
	}
}

func TestTurnsCancelWhileParked(t *testing.T) {
	turns := NewTurns(2, 0)
	a, b := turns.Participant(0), turns.Participant(1)
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- a.Exclusive(ctx, func() error { return nil }) }()
	time.Sleep(5 * time.Millisecond)
	cancel() // b is still running, so a never got its turn
	if err := <-errc; err == nil {
		t.Fatal("expected a cancellation error")
	}
	a.Done()
	ran := false
	if err := b.Exclusive(context.Background(), func() error { ran = true; return nil }); err != nil || !ran {
		t.Fatalf("b's exclusive call did not run: %v", err)
	}
	b.Done()
}
