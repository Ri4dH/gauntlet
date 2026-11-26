package work

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTicket(t *testing.T, dir, id, deps string, heldOut bool) {
	t.Helper()
	y := "id: " + id + "\ntitle: T\ndifficulty: 2\ndeps: " + deps + "\ndescription: d\nacceptance_criteria: [ok]\nheld_out: " +
		map[bool]string{true: "true", false: "false"}[heldOut] + "\nbounty: null\n"
	if err := os.WriteFile(filepath.Join(dir, id+".yaml"), []byte(y), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoadTicketsOrdersTopologically(t *testing.T) {
	dir, held := t.TempDir(), t.TempDir()
	writeTicket(t, dir, "T03", "[T02, T01]", false)
	writeTicket(t, dir, "T01", "[]", false)
	writeTicket(t, dir, "T02", "[T01]", false)
	writeTicket(t, dir, "T00", "[T03]", false)
	writeTicket(t, held, "H01", "[]", true)
	set, err := LoadTickets(dir, held)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, tk := range set.Tickets {
		ids = append(ids, tk.ID)
	}
	if strings.Join(ids, ",") != "T01,T02,T03,T00" || len(set.HeldOut) != 1 {
		t.Fatalf("order = %v, held = %v", ids, set.HeldOut)
	}
	if tk, _ := set.ByID("T02"); tk.BountyFor(4000) != 8000 {
		t.Errorf("default bounty = %d", tk.BountyFor(4000))
	}
}

func TestLoadTicketsRejectsBadSets(t *testing.T) {
	cases := map[string]func(dir string){
		"missing dep":   func(d string) { writeTicket(t, d, "T01", "[T09]", false) },
		"cycle":         func(d string) { writeTicket(t, d, "T01", "[T02]", false); writeTicket(t, d, "T02", "[T01]", false) },
		"held flag":     func(d string) { writeTicket(t, d, "T01", "[]", true) },
		"unknown field": func(d string) { os.WriteFile(filepath.Join(d, "T01.yaml"), []byte("id: T01\nbogus: 1\n"), 0o644) },
		"name mismatch": func(d string) {
			writeTicket(t, d, "T01", "[]", false)
			os.Rename(filepath.Join(d, "T01.yaml"), filepath.Join(d, "T02.yaml"))
		},
		"bad id": func(d string) { writeTicket(t, d, "t1", "[]", false) },
	}
	for name, setup := range cases {
		dir := t.TempDir()
		setup(dir)
		if _, err := LoadTickets(dir, ""); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestSeason0TicketsLoad(t *testing.T) {
	root := filepath.Join("..", "..", "seasons", "season0")
	set, err := LoadTickets(filepath.Join(root, "tickets"), filepath.Join(root, "heldout"))
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Tickets) != 20 || len(set.HeldOut) != 4 {
		t.Fatalf("got %d tickets and %d held out", len(set.Tickets), len(set.HeldOut))
	}
	pos := map[string]int{}
	for i, tk := range set.Tickets {
		pos[tk.ID] = i
	}
	for _, tk := range set.Tickets {
		for _, d := range tk.Deps {
			if pos[d] >= pos[tk.ID] {
				t.Errorf("%s comes before its dependency %s", tk.ID, d)
			}
		}
	}
}
