package report

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"

	"gauntlet/internal/events"
	"gauntlet/internal/ledger"
)

// headline metrics, in report order. lower says whether lower is better.
var headline = []struct {
	key, label string
	lower      bool
	get        func(events.GenerationStats) float64
	format     func(float64) string
}{
	{"cost_per_merged_ticket", "Cost per merged ticket", true, func(s events.GenerationStats) float64 { return s.CostPerMergedTicket },
		func(v float64) string { return fmt.Sprintf("%.0f cr ($%.4f)", v, v/ledger.CreditsPerUSD) }},
	{"escaped_bugs_per_merged_ticket", "Escaped bugs per merged ticket", true,
		func(s events.GenerationStats) float64 { return s.EscapedBugsPerMergedTicket }, func(v float64) string { return fmt.Sprintf("%.3f", v) }},
	{"completion", "Completion", false, func(s events.GenerationStats) float64 { return s.Completion },
		func(v float64) string { return fmt.Sprintf("%.0f%%", v*100) }},
	{"heldout_pass_rate", "Held-out pass rate", false, func(s events.GenerationStats) float64 { return s.HeldoutPassRate },
		func(v float64) string { return fmt.Sprintf("%.0f%%", v*100) }},
}

// firstLast returns a run's first and last finished generation stats.
func firstLast(r *Run) (events.GenerationStats, events.GenerationStats, bool) {
	gens := r.Generations()
	if len(gens) == 0 {
		return events.GenerationStats{}, events.GenerationStats{}, false
	}
	return gens[0].Stats, gens[len(gens)-1].Stats, true
}

type agg struct{ mean, min, max float64 }

func aggregate(vals []float64) agg {
	if len(vals) == 0 {
		return agg{math.NaN(), math.NaN(), math.NaN()}
	}
	a := agg{min: vals[0], max: vals[0]}
	for _, v := range vals {
		a.mean += v
		a.min, a.max = math.Min(a.min, v), math.Max(a.max, v)
	}
	a.mean /= float64(len(vals))
	return a
}

func (a agg) show(format func(float64) string) string {
	if math.IsNaN(a.mean) {
		return "—"
	}
	if a.min == a.max {
		return format(a.mean)
	}
	return fmt.Sprintf("%s (%s–%s)", format(a.mean), format(a.min), format(a.max))
}

func relChange(from, to float64) string {
	if math.IsNaN(from) || math.IsNaN(to) || from == 0 {
		return "n/a"
	}
	return fmt.Sprintf("%+.0f%%", (to-from)/from*100)
}

// values returns a metric over runs at the first (last=false) or last generation.
func values(runs []*Run, get func(events.GenerationStats) float64, last bool) []float64 {
	var out []float64
	for _, r := range runs {
		first, lst, ok := firstLast(r)
		if !ok {
			continue
		}
		if last {
			out = append(out, get(lst))
		} else {
			out = append(out, get(first))
		}
	}
	return out
}

// Verdict is the plain-language result with the rules it applied.
type Verdict struct {
	Word    string // improved | mixed | no improvement
	Holds   []bool // the four conditions, in the order of Reasons
	Reasons []string
}

// verdict applies the fixed rules of docs/season0.md: evolution's last
// generation must beat its first generation and the respawn control on
// cost per merged ticket and on escaped bugs per merged ticket, for the
// mean and for at least two thirds of the seeds.
func verdict(evo, respawn []*Run) Verdict {
	cpm := func(s events.GenerationStats) float64 { return s.CostPerMergedTicket }
	esc := func(s events.GenerationStats) float64 { return s.EscapedBugsPerMergedTicket }
	need := int(math.Ceil(float64(len(evo)) * 2 / 3))
	bySeed := map[int64]*Run{}
	for _, r := range respawn {
		bySeed[r.Seed] = r
	}
	check := func(get func(events.GenerationStats) float64, vsControl bool) bool {
		if len(evo) == 0 || (vsControl && len(respawn) == 0) {
			return false
		}
		var mean bool
		if vsControl {
			mean = aggregate(values(evo, get, true)).mean < aggregate(values(respawn, get, true)).mean
		} else {
			mean = aggregate(values(evo, get, true)).mean < aggregate(values(evo, get, false)).mean
		}
		seeds := 0
		for _, r := range evo {
			first, last, ok := firstLast(r)
			if !ok {
				continue
			}
			if !vsControl {
				if get(last) < get(first) {
					seeds++
				}
				continue
			}
			if c := bySeed[r.Seed]; c != nil {
				if _, cl, ok := firstLast(c); ok && get(last) < get(cl) {
					seeds++
				}
			}
		}
		return mean && seeds >= need
	}
	v := Verdict{Reasons: []string{
		"cost per merged ticket fell from generation 1 to the last generation",
		"escaped bugs per merged ticket fell from generation 1 to the last generation",
		"the last generation's cost per merged ticket is below the respawn control's",
		"the last generation's escaped bugs per merged ticket are below the respawn control's",
	}}
	v.Holds = []bool{check(cpm, false), check(esc, false), check(cpm, true), check(esc, true)}
	n := 0
	for _, h := range v.Holds {
		if h {
			n++
		}
	}
	switch n {
	case 4:
		v.Word = "improved"
	case 0:
		v.Word = "no improvement"
	default:
		v.Word = "mixed"
	}
	return v
}

var smallModelRe = regexp.MustCompile(`(?i)haiku|mini|nano|small|flash|lite|\b[0-9]{1,2}b\b|:[0-9]{1,2}b`)

// markdown renders report.md.
func markdown(runs []*Run, arms map[string][]*Run, armNames []string) string {
	var b strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }
	w("# Gauntlet report\n\n")

	// Setup.
	models, seeds, maxGens, popSize := map[string]bool{}, map[int64]bool{}, 0, 0
	var total int64
	var econ []string
	for _, r := range runs {
		for _, a := range r.State.Agents() {
			models[a.Model] = true
		}
		seeds[r.Seed] = true
		maxGens = max(maxGens, len(r.Generations()))
		popSize = max(popSize, len(r.Members[1]))
		total += r.TotalCost
		if r.Config != nil && econ == nil {
			e := r.Config.Economy
			popSize = max(popSize, r.Config.Population.Size)
			econ = []string{fmt.Sprintf("starting balance %d cr", e.StartingBalance), fmt.Sprintf("base rate %d cr", e.BaseRate),
				fmt.Sprintf("deposit ratio %.2f", e.DepositRatio), fmt.Sprintf("rent %d cr/round", e.RentPerRound),
				fmt.Sprintf("penalty multiplier %.1f", e.PenaltyMultiplier), fmt.Sprintf("review fee ratio %.2f", e.ReviewFeeRatio),
				fmt.Sprintf("bug bonus ratio %.2f", e.BugBonusRatio), fmt.Sprintf("claim fee %d cr", e.ClaimFee),
				fmt.Sprintf("gate retries %d", e.GateRetries)}
		}
	}
	w("## Setup\n\n")
	w("- Runs: %d (%s)\n", len(runs), armSummary(arms, armNames))
	w("- Models: %s\n", strings.Join(sortedKeys(models), ", "))
	w("- Population size: %d; generations: %d\n", popSize, maxGens)
	w("- Seeds: %s\n", joinSeeds(seeds))
	if econ != nil {
		w("- Economy: %s\n", strings.Join(econ, ", "))
	} else {
		w("- Economy: not recorded with these runs\n")
	}
	w("- Total cost: $%.2f (%d credits, every metered call)\n\n", ledger.CreditsToUSD(total), total)

	// Headline per arm.
	w("## Results by arm\n\n")
	for _, arm := range armNames {
		rs := arms[arm]
		w("### %s (%d run%s)\n\n", arm, len(rs), plural(len(rs)))
		w("| Metric | Generation 1 | Last generation | Change |\n|---|---|---|---|\n")
		for _, m := range headline {
			first, last := aggregate(values(rs, m.get, false)), aggregate(values(rs, m.get, true))
			w("| %s | %s | %s | %s |\n", m.label, first.show(m.format), last.show(m.format), relChange(first.mean, last.mean))
		}
		w("\nValues are the mean across seeds, with the min–max range when seeds differ.\n\n")
	}

	// Evolution vs control.
	evo := arms["evolution"]
	w("## Evolution vs control\n\n")
	controls := 0
	for _, arm := range armNames {
		if arm == "evolution" || len(evo) == 0 {
			continue
		}
		controls++
		w("Last generation, evolution minus %s:\n\n| Metric | Evolution | %s | Difference |\n|---|---|---|---|\n", arm, arm)
		for _, m := range headline {
			e, c := aggregate(values(evo, m.get, true)), aggregate(values(arms[arm], m.get, true))
			w("| %s | %s | %s | %s (%s) |\n", m.label, m.format(e.mean), m.format(c.mean), signed(m.format, e.mean-c.mean), relChange(c.mean, e.mean))
		}
		w("\n")
	}
	if controls == 0 {
		w("No control run was given (`--compare`), so evolution cannot be compared with a control.\n\n")
	}

	// Verdict.
	v := verdict(evo, arms["respawn"])
	w("## Verdict: %s\n\n", v.Word)
	for i, r := range v.Reasons {
		mark := "no"
		if v.Holds[i] {
			mark = "yes"
		}
		w("- %s: **%s**\n", r, mark)
	}
	w("\nEach condition must hold for the mean and for at least two thirds of the seeds. \"Improved\" needs all four, \"mixed\" some, \"no improvement\" none.\n\n")

	// Caveats.
	w("## Caveats\n\n")
	w("- %d seed%s", len(seeds), plural(len(seeds)))
	if len(seeds) < 3 {
		w(": fewer than 3, so seed-to-seed variation is not measured well")
	}
	w(".\n")
	tickets := 0
	for _, r := range runs {
		tickets = max(tickets, r.Tickets)
	}
	w("- %d ticket%s per generation", tickets, plural(tickets))
	if tickets < 20 {
		w(": a small sample")
	}
	w(".\n")
	allFake, allSmall := true, true
	for m := range models {
		allFake = allFake && strings.HasPrefix(m, "fake-")
		allSmall = allSmall && (strings.HasPrefix(m, "fake-") || smallModelRe.MatchString(m))
	}
	switch {
	case allFake:
		w("- Every model was a fake (deterministic test) model: these numbers test the harness, not models.\n")
	case allSmall:
		w("- The model pool included only small models.\n")
	default:
		w("- The model pool included models larger than the small tier.\n")
	}
	if len(arms["respawn"]) == 0 {
		w("- There is no respawn control, so the verdict cannot be \"improved\".\n")
	}
	w("\n")

	// Best genome per arm.
	w("## Best genome per arm\n\n")
	for _, arm := range armNames {
		r, genome, fit := best(arms[arm])
		if r == nil {
			continue
		}
		w("### %s: %s (fitness %d in %s)\n\n", arm, genome, fit, r.ID)
		if files, err := Export(r, genome, "claude-md"); err == nil {
			w("````markdown\n%s````\n\n", files[0].Data)
		}
	}

	highlights(&b, runs)
	return b.String()
}

// best is the genome with the highest last-generation fitness in an arm.
func best(runs []*Run) (*Run, string, int64) {
	var br *Run
	var bg string
	var bf int64 = math.MinInt64
	for _, r := range runs {
		gens := r.Generations()
		if len(gens) == 0 {
			continue
		}
		last := gens[len(gens)-1]
		ids := sortedKeys64(last.Stats.AgentFitness)
		for _, id := range ids {
			f := last.Stats.AgentFitness[id]
			if a, ok := r.State.Agent(id); ok && f > bf {
				br, bg, bf = r, a.GenomeID, f
			}
		}
	}
	return br, bg, bf
}

func highlights(b *strings.Builder, runs []*Run) {
	w := func(format string, args ...any) { fmt.Fprintf(b, format, args...) }
	type bugAt struct {
		r *Run
		b Bug
	}
	var bugs []bugAt
	type claimAt struct {
		r *Run
		c Claim
	}
	var claims []claimAt
	var bestSub *Sub
	var subRun *Run
	for _, r := range runs {
		for _, x := range r.Bugs {
			bugs = append(bugs, bugAt{r, x})
		}
		for _, c := range r.Claims {
			claims = append(claims, claimAt{r, c})
		}
		for i := range r.Subs {
			s := r.Subs[i]
			if s.Accepted && (bestSub == nil || s.Profit() > bestSub.Profit()) {
				bestSub, subRun = &s, r
			}
		}
	}
	sort.SliceStable(bugs, func(i, j int) bool {
		if bugs[i].b.Clawback != bugs[j].b.Clawback {
			return bugs[i].b.Clawback > bugs[j].b.Clawback
		}
		return len(bugs[i].b.Tests) > len(bugs[j].b.Tests)
	})
	w("## Highlights\n\nReplay a highlight with `gauntlet serve --replay <run>` and open `/?clip=<from>-<to>`.\n\n")
	w("### Biggest escaped bugs\n\n")
	if len(bugs) == 0 {
		w("None.\n\n")
	}
	for _, x := range bugs[:min(5, len(bugs))] {
		w("- %s %s: ticket %s, attempt %s by %s (%s), %d test%s, %s, clawback %d cr — `?clip=%s` in %s\n", x.r.ID, x.b.ID,
			x.b.TicketID, x.b.AttemptID, x.b.AgentID, x.b.Model, len(x.b.Tests), plural(len(x.b.Tests)), x.b.Method, x.b.Clawback,
			clip(x.b.FromSeq, x.b.Seq), x.r.ID)
	}
	w("\n### Verified bug claims\n\n")
	if len(claims) == 0 {
		w("None.\n\n")
	}
	for _, x := range claims[:min(5, len(claims))] {
		w("- %s %s: reviewer %s on attempt %s (%s) — `?clip=%s` in %s\n", x.r.ID, x.c.ID, x.c.ReviewerID, x.c.AttemptID, x.c.Reason,
			clip(x.c.FromSeq, x.c.Seq), x.r.ID)
	}
	w("\n### Most profitable subcontract\n\n")
	if bestSub == nil {
		w("None accepted.\n")
	} else {
		w("- %s %s: %s took it from attempt %s, paid %d cr, spent %d cr in tokens, profit %d cr — `?clip=%s` in %s\n", subRun.ID,
			bestSub.ID, bestSub.AgentID, bestSub.ContractorAttempt, bestSub.Payment, bestSub.Cost, bestSub.Profit(),
			clip(bestSub.FromSeq, bestSub.Seq), subRun.ID)
	}
}

func clip(from, to int64) string {
	if from <= 0 || from > to {
		from = max(1, to-50)
	}
	return fmt.Sprintf("%d-%d", from, to+1)
}

func signed(format func(float64) string, v float64) string {
	if v > 0 {
		return "+" + format(v)
	}
	return format(v)
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func armSummary(arms map[string][]*Run, names []string) string {
	parts := make([]string, len(names))
	for i, a := range names {
		parts[i] = fmt.Sprintf("%s ×%d", a, len(arms[a]))
	}
	return strings.Join(parts, ", ")
}

func joinSeeds(seeds map[int64]bool) string {
	var s []int64
	for k := range seeds {
		s = append(s, k)
	}
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	parts := make([]string, len(s))
	for i, v := range s {
		parts[i] = fmt.Sprint(v)
	}
	return strings.Join(parts, ", ")
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortedKeys64(m map[string]int64) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
