// Package work holds tickets, the ticket dependency graph, attempts and the
// round scheduler. This file loads and validates season ticket files.
package work

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Ticket is one ticket file (tickets/T01.yaml, heldout/H01.yaml).
type Ticket struct {
	ID                 string   `yaml:"id" json:"id"`
	Title              string   `yaml:"title" json:"title"`
	Difficulty         int      `yaml:"difficulty" json:"difficulty"`
	Deps               []string `yaml:"deps" json:"deps"`
	Description        string   `yaml:"description" json:"description"`
	AcceptanceCriteria []string `yaml:"acceptance_criteria" json:"acceptance_criteria"`
	HeldOut            bool     `yaml:"held_out" json:"held_out"`
	// Bounty is nil for the default difficulty × base_rate.
	Bounty *int64 `yaml:"bounty" json:"bounty"`
}

// BountyFor returns the ticket's bounty in credits.
func (t Ticket) BountyFor(baseRate int64) int64 {
	if t.Bounty != nil {
		return *t.Bounty
	}
	return int64(t.Difficulty) * baseRate
}

// TicketSet is a season's tickets: the regular ones in topological order and
// the held-out ones.
type TicketSet struct {
	Tickets []Ticket
	HeldOut []Ticket
}

// ByID returns a ticket (regular or held-out) by ID.
func (s TicketSet) ByID(id string) (Ticket, bool) {
	for _, list := range [][]Ticket{s.Tickets, s.HeldOut} {
		for _, t := range list {
			if t.ID == id {
				return t, true
			}
		}
	}
	return Ticket{}, false
}

var ticketIDRe = regexp.MustCompile(`^[A-Z][A-Z0-9_-]{0,15}$`)

const maxTicketFile = 64 << 10

// LoadTickets loads every *.yaml file in ticketsDir (regular tickets) and
// heldoutDir (held-out tickets; may be empty), validates them and orders the
// regular tickets topologically (ties broken by ID).
func LoadTickets(ticketsDir, heldoutDir string) (TicketSet, error) {
	var problems []string
	regular, ps := loadDir(ticketsDir, false)
	problems = append(problems, ps...)
	var held []Ticket
	if heldoutDir != "" {
		held, ps = loadDir(heldoutDir, true)
		problems = append(problems, ps...)
	}
	seen := map[string]bool{}
	for _, t := range append(append([]Ticket(nil), regular...), held...) {
		if seen[t.ID] {
			problems = append(problems, fmt.Sprintf("%s: duplicate ticket id", t.ID))
		}
		seen[t.ID] = true
	}
	ids := map[string]bool{}
	for _, t := range regular {
		ids[t.ID] = true
	}
	for _, t := range regular {
		for _, d := range t.Deps {
			if !ids[d] {
				problems = append(problems, fmt.Sprintf("%s: dependency %q does not exist", t.ID, d))
			}
		}
	}
	for _, t := range held {
		if len(t.Deps) > 0 {
			problems = append(problems, fmt.Sprintf("%s: held-out tickets apply on top of the full reference and take no deps", t.ID))
		}
	}
	if len(problems) > 0 {
		return TicketSet{}, fmt.Errorf("invalid tickets:\n  - %s", strings.Join(problems, "\n  - "))
	}
	ordered, err := TopoOrder(regular)
	if err != nil {
		return TicketSet{}, err
	}
	return TicketSet{Tickets: ordered, HeldOut: held}, nil
}

func loadDir(dir string, heldOut bool) ([]Ticket, []string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, []string{fmt.Sprintf("read %s: %v", dir, err)}
	}
	var out []Ticket
	var problems []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		if e.Type()&os.ModeSymlink != 0 {
			problems = append(problems, fmt.Sprintf("%s: ticket files must not be symlinks", path))
			continue
		}
		t, err := parseTicket(path)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		if want := strings.TrimSuffix(e.Name(), ".yaml"); t.ID != want {
			problems = append(problems, fmt.Sprintf("%s: id %q does not match the file name", path, t.ID))
		}
		if t.HeldOut != heldOut {
			problems = append(problems, fmt.Sprintf("%s: held_out must be %v in this directory", path, heldOut))
		}
		out = append(out, t)
	}
	if len(out) == 0 && len(problems) == 0 {
		problems = append(problems, fmt.Sprintf("%s: no ticket files", dir))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, problems
}

func parseTicket(path string) (Ticket, error) {
	f, err := os.Open(path)
	if err != nil {
		return Ticket{}, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxTicketFile+1))
	if err != nil {
		return Ticket{}, err
	}
	if len(data) > maxTicketFile {
		return Ticket{}, fmt.Errorf("%s: larger than %d bytes", path, maxTicketFile)
	}
	var t Ticket
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&t); err != nil {
		if errors.Is(err, io.EOF) {
			err = errors.New("empty file")
		}
		return Ticket{}, fmt.Errorf("%s: %w", path, err)
	}
	if err := t.Validate(); err != nil {
		return Ticket{}, fmt.Errorf("%s: %w", path, err)
	}
	return t, nil
}

// Validate checks one ticket's fields.
func (t Ticket) Validate() error {
	var p []string
	if !ticketIDRe.MatchString(t.ID) {
		p = append(p, fmt.Sprintf("id %q must match %s", t.ID, ticketIDRe))
	}
	if n := len([]rune(strings.TrimSpace(t.Title))); n == 0 || n > 80 {
		p = append(p, "title must be 1-80 characters")
	}
	if t.Difficulty < 1 || t.Difficulty > 5 {
		p = append(p, "difficulty must be 1-5")
	}
	if n := len(strings.TrimSpace(t.Description)); n == 0 || n > 8000 {
		p = append(p, "description must be 1-8000 characters")
	}
	if len(t.AcceptanceCriteria) == 0 {
		p = append(p, "at least one acceptance criterion is required")
	}
	for _, c := range t.AcceptanceCriteria {
		if n := len([]rune(c)); n == 0 || n > 300 {
			p = append(p, "acceptance criteria must be 1-300 characters each")
		}
	}
	if t.Bounty != nil && *t.Bounty <= 0 {
		p = append(p, "bounty must be null or > 0")
	}
	seen := map[string]bool{}
	for _, d := range t.Deps {
		if d == t.ID {
			p = append(p, "a ticket cannot depend on itself")
		}
		if seen[d] {
			p = append(p, fmt.Sprintf("duplicate dependency %q", d))
		}
		seen[d] = true
	}
	if len(p) > 0 {
		return errors.New(strings.Join(p, "; "))
	}
	return nil
}

// TopoOrder orders tickets so every ticket comes after its dependencies,
// breaking ties by ID (Kahn's algorithm). It fails on cycles.
func TopoOrder(tickets []Ticket) ([]Ticket, error) {
	byID := map[string]Ticket{}
	indeg := map[string]int{}
	children := map[string][]string{}
	for _, t := range tickets {
		byID[t.ID] = t
		indeg[t.ID] += 0
		for _, d := range t.Deps {
			indeg[t.ID]++
			children[d] = append(children[d], t.ID)
		}
	}
	var ready []string
	for id, n := range indeg {
		if n == 0 {
			ready = append(ready, id)
		}
	}
	var out []Ticket
	for len(ready) > 0 {
		sort.Strings(ready)
		id := ready[0]
		ready = ready[1:]
		out = append(out, byID[id])
		for _, c := range children[id] {
			if indeg[c]--; indeg[c] == 0 {
				ready = append(ready, c)
			}
		}
	}
	if len(out) != len(tickets) {
		var stuck []string
		for id, n := range indeg {
			if n > 0 {
				stuck = append(stuck, id)
			}
		}
		sort.Strings(stuck)
		return nil, fmt.Errorf("ticket dependencies form a cycle among %v", stuck)
	}
	return out, nil
}
