package report

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"gauntlet/internal/events"
	"gauntlet/internal/proj"
)

func f64(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
func i64(v int64) string   { return strconv.FormatInt(v, 10) }
func itoa(v int) string    { return strconv.Itoa(v) }

func jsonCell(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func writeCSV(path string, header []string, rows [][]string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	w := csv.NewWriter(f)
	if err := w.Write(header); err != nil {
		f.Close()
		return err
	}
	if err := w.WriteAll(rows); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

func runCols(r *Run) []string { return []string{r.ID, i64(r.Seed), r.Arm} }

// generationsCSV: run ID, seed, arm, generation, then every GenerationStats field.
func generationsCSV(path string, runs []*Run) error {
	header := []string{"run_id", "seed", "arm", "generation", "completion", "tickets_merged", "cost_per_merged_ticket",
		"escaped_bugs_per_merged_ticket", "total_cost_usd", "heldout_pass_rate", "heldout_cost_per_pass", "system_cost_usd",
		"population_composition", "agent_balances", "agent_fitness"}
	var rows [][]string
	for _, r := range runs {
		for _, g := range r.Generations() {
			s := g.Stats
			rows = append(rows, append(runCols(r), itoa(g.Generation), f64(s.Completion), itoa(s.TicketsMerged),
				f64(s.CostPerMergedTicket), f64(s.EscapedBugsPerMergedTicket), f64(s.TotalCostUSD), f64(s.HeldoutPassRate),
				f64(s.HeldoutCostPerPass), f64(s.SystemCostUSD), jsonCell(nonNilInt(s.PopulationComposition)),
				jsonCell(nonNil64(s.AgentBalances)), jsonCell(nonNil64(s.AgentFitness))))
		}
	}
	return writeCSV(path, header, rows)
}

func nonNilInt(m map[string]int) map[string]int {
	if m == nil {
		return map[string]int{}
	}
	return m
}

func nonNil64(m map[string]int64) map[string]int64 {
	if m == nil {
		return map[string]int64{}
	}
	return m
}

// metricHeader and metricCols are the agent metrics of docs/economy.md.
var metricHeader = []string{"tickets_merged", "attempts", "merge_rate", "escaped_bugs", "escaped_per_merged", "bugs_caught",
	"tokens_total", "cost_total", "cost_total_usd", "cost_per_merged", "cost_per_merged_usd", "profit", "rounds_survived",
	"generations_survived", "subcontracts_given", "subcontracts_taken", "subcontract_acceptance_rate"}

func metricCols(m proj.Metrics) []string {
	return []string{itoa(m.TicketsMerged), itoa(m.Attempts), f64(m.MergeRate), itoa(m.EscapedBugs), f64(m.EscapedPerMerged),
		itoa(m.BugsCaught), i64(m.TokensTotal), i64(m.CostTotal), f64(m.CostTotalUSD), f64(m.CostPerMerged),
		f64(m.CostPerMergedUSD), i64(m.Profit), itoa(m.RoundsSurvived), itoa(m.GenerationsSurvived), itoa(m.SubcontractsGiven),
		itoa(m.SubcontractsTaken), f64(m.SubcontractAcceptanceRate)}
}

// agentRow is one agent in one generation.
type agentRow struct {
	run *Run
	gen int
	a   proj.Agent
	m   proj.Metrics
}

func agentRows(runs []*Run) []agentRow {
	var out []agentRow
	for _, r := range runs {
		agents := map[string]proj.Agent{}
		for _, a := range r.State.Agents() {
			agents[a.ID] = a
		}
		for _, g := range r.Generations() {
			for _, id := range r.Members[g.Generation] {
				if a, ok := agents[id]; ok {
					out = append(out, agentRow{run: r, gen: g.Generation, a: a, m: r.State.AgentMetrics(id, g.Generation)})
				}
			}
		}
	}
	return out
}

// agentsCSV: one row per agent per generation.
func agentsCSV(path string, rows []agentRow) error {
	header := append([]string{"run_id", "seed", "arm", "generation", "agent_id", "name", "genome_id", "model", "lineage_root"}, metricHeader...)
	var out [][]string
	for _, r := range rows {
		cols := append(runCols(r.run), itoa(r.gen), r.a.ID, r.a.Name, r.a.GenomeID, r.a.Model, r.a.Lineage)
		out = append(out, append(cols, metricCols(r.m)...))
	}
	return writeCSV(path, header, out)
}

// modelsCSV: metrics summed per model per arm (rates recomputed).
func modelsCSV(path string, rows []agentRow) error {
	type key struct{ arm, model string }
	sums := map[key]*proj.Metrics{}
	counts := map[key]int{}
	for _, r := range rows {
		k := key{r.run.Arm, r.a.Model}
		if sums[k] == nil {
			sums[k] = &proj.Metrics{}
		}
		sums[k].Add(r.m)
		counts[k]++
	}
	keys := make([]key, 0, len(sums))
	for k := range sums {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].arm != keys[j].arm {
			return armOrder(keys[i].arm) < armOrder(keys[j].arm)
		}
		return keys[i].model < keys[j].model
	})
	header := append([]string{"arm", "model", "agent_generations"}, metricHeader...)
	var out [][]string
	for _, k := range keys {
		out = append(out, append([]string{k.arm, k.model, itoa(counts[k])}, metricCols(sums[k].Finish())...))
	}
	return writeCSV(path, header, out)
}

// bugsCSV: every escaped bug.
func bugsCSV(path string, runs []*Run) error {
	header := []string{"run_id", "seed", "arm", "generation", "bug_id", "ticket_id", "attempt_id", "agent_id", "model", "tests",
		"method", "clawback", "from_seq", "seq"}
	var rows [][]string
	for _, r := range runs {
		for _, b := range r.Bugs {
			rows = append(rows, append(runCols(r), itoa(b.Generation), b.ID, b.TicketID, b.AttemptID, b.AgentID, b.Model,
				strings.Join(b.Tests, " "), b.Method, i64(b.Clawback), i64(b.FromSeq), i64(b.Seq)))
		}
	}
	return writeCSV(path, header, rows)
}

// lineageJSON: the lineage DAG of each run.
func lineageJSON(path string, runs []*Run) error {
	out := map[string]proj.LineageView{}
	for _, r := range runs {
		out[r.ID] = r.State.Lineage()
	}
	return writeJSON(path, out)
}

// chartMetrics are the per-generation series written to charts/.
var chartMetrics = map[string]func(events.GenerationStats) float64{
	"completion":                     func(s events.GenerationStats) float64 { return s.Completion },
	"tickets_merged":                 func(s events.GenerationStats) float64 { return float64(s.TicketsMerged) },
	"cost_per_merged_ticket":         func(s events.GenerationStats) float64 { return s.CostPerMergedTicket },
	"escaped_bugs_per_merged_ticket": func(s events.GenerationStats) float64 { return s.EscapedBugsPerMergedTicket },
	"total_cost_usd":                 func(s events.GenerationStats) float64 { return s.TotalCostUSD },
	"heldout_pass_rate":              func(s events.GenerationStats) float64 { return s.HeldoutPassRate },
	"heldout_cost_per_pass":          func(s events.GenerationStats) float64 { return s.HeldoutCostPerPass },
}

type series struct {
	RunID  string       `json:"run_id"`
	Arm    string       `json:"arm"`
	Seed   int64        `json:"seed"`
	Points [][2]float64 `json:"points"` // [generation, value]
}

// charts writes charts/<metric>.json and charts/population_composition.json.
func charts(dir string, runs []*Run) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for name, get := range chartMetrics {
		out := struct {
			Metric string   `json:"metric"`
			Series []series `json:"series"`
		}{Metric: name, Series: []series{}}
		for _, r := range runs {
			s := series{RunID: r.ID, Arm: r.Arm, Seed: r.Seed, Points: [][2]float64{}}
			for _, g := range r.Generations() {
				s.Points = append(s.Points, [2]float64{float64(g.Generation), get(g.Stats)})
			}
			out.Series = append(out.Series, s)
		}
		if err := writeJSON(filepath.Join(dir, name+".json"), out); err != nil {
			return err
		}
	}
	type comp struct {
		RunID       string                    `json:"run_id"`
		Arm         string                    `json:"arm"`
		Seed        int64                     `json:"seed"`
		Generations map[string]map[string]int `json:"generations"` // generation -> model -> agents
	}
	var comps []comp
	for _, r := range runs {
		c := comp{RunID: r.ID, Arm: r.Arm, Seed: r.Seed, Generations: map[string]map[string]int{}}
		for _, g := range r.Generations() {
			c.Generations[fmt.Sprint(g.Generation)] = nonNilInt(g.Stats.PopulationComposition)
		}
		comps = append(comps, c)
	}
	return writeJSON(filepath.Join(dir, "population_composition.json"),
		struct {
			Metric string `json:"metric"`
			Series []comp `json:"series"`
		}{"population_composition", comps})
}

func armOrder(arm string) int {
	switch arm {
	case "evolution":
		return 0
	case "respawn":
		return 1
	case "static":
		return 2
	}
	return 3
}
