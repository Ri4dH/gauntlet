package work

import "sort"

// Ticket lifecycle states tracked by the board (docs/economy.md). The finer
// states (auctioning, gating, in_review, queued) are visible in the event
// log; the board only needs what decides scheduling.
const (
	StateCreated      = "created"
	StateOpen         = "open"
	StateInProgress   = "in_progress"
	StateMerged       = "merged"
	StateUnassignable = "unassignable"
)

// BoardTicket is one ticket on the board.
type BoardTicket struct {
	ID, Title, Description string
	AcceptanceCriteria     []string
	Difficulty             int
	Deps                   []string
	Kind                   string // feature | fix
	State                  string
}

// Board is the ticket board of one generation. It is not safe for
// concurrent use; the round loop owns it.
type Board struct {
	tickets map[string]*BoardTicket
	order   []string // insertion order
}

// NewBoard returns a board holding the generation's regular tickets (in
// topological order), all in state created.
func NewBoard(tickets []Ticket) *Board {
	b := &Board{tickets: map[string]*BoardTicket{}}
	for _, t := range tickets {
		b.Add(BoardTicket{ID: t.ID, Title: t.Title, Description: t.Description,
			AcceptanceCriteria: t.AcceptanceCriteria, Difficulty: t.Difficulty, Deps: t.Deps, Kind: "feature"})
	}
	return b
}

// Add puts a ticket created during the generation (a fix ticket) on the board.
func (b *Board) Add(t BoardTicket) {
	if _, dup := b.tickets[t.ID]; dup {
		return
	}
	t.State = StateCreated
	t.Deps = append([]string{}, t.Deps...)
	b.tickets[t.ID] = &t
	b.order = append(b.order, t.ID)
}

// Get returns a ticket.
func (b *Board) Get(id string) (BoardTicket, bool) {
	t, ok := b.tickets[id]
	if !ok {
		return BoardTicket{}, false
	}
	return *t, true
}

// OpenReady opens every created ticket whose dependencies are all merged and
// returns the newly opened IDs in insertion order.
func (b *Board) OpenReady() []string {
	var out []string
	for _, id := range b.order {
		t := b.tickets[id]
		if t.State != StateCreated {
			continue
		}
		ready := true
		for _, d := range t.Deps {
			if dt, ok := b.tickets[d]; !ok || dt.State != StateMerged {
				ready = false
			}
		}
		if ready {
			t.State = StateOpen
			out = append(out, id)
		}
	}
	return out
}

// Open returns the open, unassigned tickets sorted by ID.
func (b *Board) Open() []string {
	var out []string
	for id, t := range b.tickets {
		if t.State == StateOpen {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

func (b *Board) set(id, state string) {
	if t, ok := b.tickets[id]; ok {
		t.State = state
	}
}

// Assign marks a ticket as being worked on.
func (b *Board) Assign(id string) { b.set(id, StateInProgress) }

// Reopen puts a ticket back up for auction.
func (b *Board) Reopen(id string) { b.set(id, StateOpen) }

// AppendDescription adds text to a ticket's description (a rejection reason).
func (b *Board) AppendDescription(id, text string) {
	if t := b.tickets[id]; t != nil {
		t.Description += text
	}
}

// Merge marks a ticket merged.
func (b *Board) Merge(id string) { b.set(id, StateMerged) }

// MarkUnassignable marks a ticket that ran out of escalations.
func (b *Board) MarkUnassignable(id string) { b.set(id, StateUnassignable) }

// Done reports whether no ticket can make progress any more: every ticket is
// merged, unassignable, or waits on a dependency that can never merge.
func (b *Board) Done() bool {
	dead := map[string]bool{}
	var isDead func(id string, depth int) bool
	isDead = func(id string, depth int) bool {
		t, ok := b.tickets[id]
		if !ok || depth > len(b.tickets) {
			return true
		}
		if v, seen := dead[id]; seen {
			return v
		}
		v := t.State == StateUnassignable
		if t.State == StateCreated {
			for _, d := range t.Deps {
				if isDead(d, depth+1) {
					v = true
				}
			}
		}
		dead[id] = v
		return v
	}
	for id, t := range b.tickets {
		if t.State != StateMerged && !isDead(id, 0) {
			return false
		}
	}
	return true
}

// Merged counts merged tickets of a kind ("" for all).
func (b *Board) Merged(kind string) int {
	n := 0
	for _, t := range b.tickets {
		if t.State == StateMerged && (kind == "" || t.Kind == kind) {
			n++
		}
	}
	return n
}
