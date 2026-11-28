package work

import (
	"reflect"
	"testing"
)

func TestBoardOpensTicketsWhenDepsMerge(t *testing.T) {
	b := NewBoard([]Ticket{
		{ID: "T01", Difficulty: 1},
		{ID: "T02", Difficulty: 1, Deps: []string{"T01"}},
		{ID: "T03", Difficulty: 2, Deps: []string{"T01", "T02"}},
	})
	if got := b.OpenReady(); !reflect.DeepEqual(got, []string{"T01"}) {
		t.Fatalf("first open = %v", got)
	}
	b.Assign("T01")
	if len(b.Open()) != 0 || len(b.OpenReady()) != 0 {
		t.Fatal("an assigned ticket must not be open, and nothing else is ready")
	}
	b.Reopen("T01")
	if !reflect.DeepEqual(b.Open(), []string{"T01"}) {
		t.Fatalf("reopened = %v", b.Open())
	}
	b.Merge("T01")
	if got := b.OpenReady(); !reflect.DeepEqual(got, []string{"T02"}) {
		t.Fatalf("after T01 merged = %v", got)
	}
	b.Add(BoardTicket{ID: "FIX-001", Deps: []string{"T01"}, Kind: "fix"})
	if got := b.OpenReady(); !reflect.DeepEqual(got, []string{"FIX-001"}) {
		t.Fatalf("fix ticket = %v", got)
	}
	b.Merge("T02")
	b.OpenReady()
	b.MarkUnassignable("T03")
	if b.Done() {
		t.Fatal("the fix ticket is still open")
	}
	b.Merge("FIX-001")
	if !b.Done() || b.Merged("feature") != 2 || b.Merged("") != 3 {
		t.Fatalf("done=%v feature=%d all=%d", b.Done(), b.Merged("feature"), b.Merged(""))
	}

	blocked := NewBoard([]Ticket{{ID: "A"}, {ID: "B", Deps: []string{"A"}}, {ID: "C", Deps: []string{"B"}}})
	blocked.OpenReady()
	blocked.MarkUnassignable("A")
	if !blocked.Done() {
		t.Error("tickets behind an unassignable dependency can never open; the board should be done")
	}
}
