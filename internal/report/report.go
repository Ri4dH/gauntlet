package report

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// OutputFiles are the files Write produces (docs/season0.md), besides charts/*.json.
var OutputFiles = []string{"generations.csv", "agents.csv", "models.csv", "lineage.json", "bugs.csv", "report.md"}

// Write writes the report for runs (every arm together) into out.
func Write(runs []*Run, out string) error {
	if len(runs) == 0 {
		return fmt.Errorf("report: no runs")
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	runs = append([]*Run(nil), runs...)
	sort.SliceStable(runs, func(i, j int) bool {
		if runs[i].Arm != runs[j].Arm {
			return armOrder(runs[i].Arm) < armOrder(runs[j].Arm)
		}
		if runs[i].Seed != runs[j].Seed {
			return runs[i].Seed < runs[j].Seed
		}
		return runs[i].ID < runs[j].ID
	})
	arms := map[string][]*Run{}
	var names []string
	for _, r := range runs {
		if _, ok := arms[r.Arm]; !ok {
			names = append(names, r.Arm)
		}
		arms[r.Arm] = append(arms[r.Arm], r)
	}
	rows := agentRows(runs)
	steps := []func() error{
		func() error { return generationsCSV(filepath.Join(out, "generations.csv"), runs) },
		func() error { return agentsCSV(filepath.Join(out, "agents.csv"), rows) },
		func() error { return modelsCSV(filepath.Join(out, "models.csv"), rows) },
		func() error { return lineageJSON(filepath.Join(out, "lineage.json"), runs) },
		func() error { return bugsCSV(filepath.Join(out, "bugs.csv"), runs) },
		func() error { return charts(filepath.Join(out, "charts"), runs) },
		func() error {
			return os.WriteFile(filepath.Join(out, "report.md"), []byte(markdown(runs, arms, names)), 0o644)
		},
	}
	for _, s := range steps {
		if err := s(); err != nil {
			return err
		}
	}
	return nil
}
