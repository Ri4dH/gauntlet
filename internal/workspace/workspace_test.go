package workspace

import (
	"strings"
	"testing"

	"gauntlet/internal/config"
)

func TestParseDraft(t *testing.T) {
	d, err := parseDraft("Here you go:\n```json\n{\"title\":\"Add mul\",\"description\":\"Add mul(a, b).\",\"acceptance_criteria\":[\"mul(3,4)==12\"],\"difficulty\":2,\"bounty\":0,\"files_hint\":[\"calc.py\"]}\n```")
	if err != nil || d.Title != "Add mul" || d.Difficulty != 2 || len(d.AcceptanceCriteria) != 1 {
		t.Fatalf("draft = %+v %v", d, err)
	}
	for _, bad := range []string{"no json", `{"title":"","description":"x","difficulty":1}`, `{"title":"t","description":"d","difficulty":9}`,
		`{"title":"t","description":"d","difficulty":1,"extra":1,"acceptance_criteria":[""]}`} {
		if _, err := parseDraft(bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestBountyAndCommands(t *testing.T) {
	install := "pip install -e ."
	w := config.DefaultWorkspace()
	w.InstallCommand = &install
	w.TestCommand = "pytest -q --junitxml=/out/report.xml"
	w.Economy.BaseRate = 4000
	w.Budget.PerRequestMaxUSD = 1.00 // 10000 credits
	r := &Runner{w: w}
	if got := r.capBounty(0, 2); got != 8000 {
		t.Errorf("default bounty %d", got)
	}
	if got := r.capBounty(0, 5); got != 10000 {
		t.Errorf("capped default bounty %d", got)
	}
	if got := r.capBounty(50000, 1); got != 10000 {
		t.Errorf("capped bounty %d", got)
	}
	if got := gateCommand(w); !strings.HasPrefix(got, "rm -rf /tmp/ws && mkdir -p /tmp/ws && cp -R /work/. /tmp/ws && cd /tmp/ws && (pip install -e .) && pytest") {
		t.Errorf("gate command %q", got)
	}
	if got := agentTestCommand(w); got != "pytest -q --junitxml=/tmp/report.xml" {
		t.Errorf("agent test command %q", got)
	}
}
