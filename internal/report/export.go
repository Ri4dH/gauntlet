package report

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"gauntlet/internal/api"
	"gauntlet/internal/events"
	"gauntlet/internal/evolution"
	"gauntlet/internal/ledger"
)

// Export formats (gauntlet export --format, GET /api/genomes/{id}/export).
var Formats = []string{"yaml", "claude-md", "agents-md", "skill"}

// File is one exported file; Path is relative (a skill is a directory).
type File struct {
	Path string
	Data []byte
}

// ErrUnknownGenome is returned for a genome the run does not have.
var ErrUnknownGenome = errors.New("unknown genome")

// Export renders a genome of the run. Exports hold only the genome and
// numbers from the event log: never hidden tests or fixture content.
func Export(r *Run, genomeID, format string) ([]File, error) {
	g, ok := r.Genome(genomeID)
	if !ok {
		return nil, fmt.Errorf("%w %s", ErrUnknownGenome, genomeID)
	}
	p := r.Provenance(genomeID)
	switch format {
	case "yaml":
		b, err := yaml.Marshal(g)
		if err != nil {
			return nil, err
		}
		return []File{{Path: g.ID + ".yaml", Data: append([]byte(provenanceLines(p, "# ")), b...)}}, nil
	case "claude-md":
		return []File{{Path: "CLAUDE.md", Data: []byte("<!--\n" + provenanceLines(p, "") + "-->\n\n" + instructions(g))}}, nil
	case "agents-md":
		return []File{{Path: "AGENTS.md", Data: []byte("<!--\n" + provenanceLines(p, "") + "-->\n\n" + instructions(g))}}, nil
	case "skill":
		name := skillName(r.repoName(), g.ID)
		front := fmt.Sprintf("---\nname: %s\ndescription: %s\n---\n\n", name, yamlString("Working style evolved by Gauntlet for "+r.repoName()))
		body := front + "<!--\n" + provenanceLines(p, "") + "-->\n\n" + instructions(g)
		return []File{{Path: name + "/SKILL.md", Data: []byte(body)}}, nil
	}
	return nil, fmt.Errorf("unknown export format %q (use %s)", format, strings.Join(Formats, ", "))
}

func provenanceLines(p Provenance, prefix string) string {
	var b strings.Builder
	line := func(format string, args ...any) { b.WriteString(prefix + fmt.Sprintf(format, args...) + "\n") }
	line("Exported by Gauntlet")
	line("season: %s", p.Season)
	line("generation: %d", p.Generation)
	if p.Rank > 0 {
		line("fitness rank: %d of %d", p.Rank, p.Of)
	} else {
		line("fitness rank: unknown")
	}
	if p.HeldoutRate >= 0 {
		line("held-out pass rate: %.0f%%", p.HeldoutRate*100)
	} else {
		line("held-out pass rate: not evaluated")
	}
	line("cost per merged ticket: %.0f credits ($%.4f)", p.CostPerMerged, p.CostPerMerged/ledger.CreditsPerUSD)
	if len(p.Parents) == 0 {
		line("parents: none (seed genome)")
	} else {
		line("parents: %s", strings.Join(p.Parents, ", "))
	}
	return b.String()
}

// instructions is the markdown body of claude-md, agents-md and skill.
func instructions(g evolution.Genome) string {
	var b strings.Builder
	b.WriteString("# Working style\n\n")
	for _, l := range workingStyle(g) {
		b.WriteString("- " + l + "\n")
	}
	b.WriteString("\n# Additional guidance\n\n")
	if a := strings.TrimSpace(g.PromptAddendum); a != "" {
		b.WriteString(a + "\n")
	} else {
		b.WriteString("None.\n")
	}
	b.WriteString("\n# Recommended model\n\n" + g.Model + "\n")
	return b.String()
}

// workingStyle is one plain-language bullet per enabled trait.
func workingStyle(g evolution.Genome) []string {
	t := g.Traits
	var out []string
	switch t.Planning {
	case "brief":
		out = append(out, "Write a short plan (at most 5 steps) before your first edit.")
	case "detailed":
		out = append(out, "Write a plan of at most 10 steps, each naming the files it touches, before your first edit, and revisit it as you go.")
	}
	if t.TestFirst {
		out = append(out, "Write or update a test that captures the required behavior before changing source code.")
	}
	reads := ""
	if t.Context.MaxFileReads > 0 {
		reads = fmt.Sprintf("read at most %d files per task", t.Context.MaxFileReads)
	}
	switch {
	case t.Context.SearchFirst && reads != "":
		out = append(out, "Search before reading files; "+reads+".")
	case t.Context.SearchFirst:
		out = append(out, "Search before reading files.")
	case reads != "":
		out = append(out, strings.ToUpper(reads[:1])+reads[1:]+".")
	}
	if t.Context.MaxReadBytes > 0 {
		out = append(out, fmt.Sprintf("Read large files in parts of about %d KB.", max(1, t.Context.MaxReadBytes/1024)))
	}
	if t.RunTestsBeforeSubmit {
		out = append(out, "Run the tests after your last edit, before you finish.")
	}
	if t.SelfReview {
		out = append(out, "Review your full diff for bugs and edge cases before you finish.")
	}
	if t.ReviseOnReview {
		out = append(out, "When a reviewer requests changes, address them and submit again.")
	}
	if t.MaxTurns > 0 {
		out = append(out, fmt.Sprintf("Aim to finish within %d steps.", t.MaxTurns))
	}
	if sp := g.SubcontractPolicy; sp.Enabled {
		line := fmt.Sprintf("Delegate self-contained parts of the work when that is cheaper, spending at most %.0f%% of the task's budget on them.", sp.MaxShare*100)
		if sp.PreferCheaperModels {
			line += " Prefer cheaper models for routine parts."
		}
		out = append(out, line)
	}
	return out
}

var skillUnsafe = regexp.MustCompile(`[^a-z0-9-]+`)

func skillName(repo, genomeID string) string {
	n := "gauntlet-" + strings.Trim(skillUnsafe.ReplaceAllString(strings.ToLower(repo), "-"), "-") + "-" +
		strings.TrimPrefix(strings.ToLower(genomeID), "g_")
	n = skillUnsafe.ReplaceAllString(n, "-")
	if len(n) > 64 {
		n = strings.TrimRight(n[:64], "-")
	}
	return n
}

// yamlString quotes a scalar for frontmatter.
func yamlString(s string) string {
	b, _ := yaml.Marshal(s)
	return strings.TrimSpace(string(b))
}

// Bundle turns an export into one download: the file itself, or a zip of
// the skill directory.
func Bundle(files []File) (name, contentType string, body []byte, err error) {
	if len(files) == 1 && !strings.Contains(files[0].Path, "/") {
		ct := "text/markdown; charset=utf-8"
		if strings.HasSuffix(files[0].Path, ".yaml") {
			ct = "application/yaml"
		}
		return files[0].Path, ct, files[0].Data, nil
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range files {
		w, err := zw.Create(f.Path)
		if err != nil {
			return "", "", nil, err
		}
		if _, err := w.Write(f.Data); err != nil {
			return "", "", nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return "", "", nil, err
	}
	root := strings.SplitN(files[0].Path, "/", 2)[0]
	return root + ".zip", "application/zip", buf.Bytes(), nil
}

// StoreExporter implements api.Exporter over the event log the server
// shows.
type StoreExporter struct {
	Store func() events.Store
}

// Export implements api.Exporter.
func (e StoreExporter) Export(ctx context.Context, genomeID, format string) (string, string, []byte, error) {
	store := e.Store()
	if store == nil {
		return "", "", nil, fmt.Errorf("%w: no season is loaded", api.ErrConflict)
	}
	r, err := FromStore(ctx, store)
	if err != nil {
		return "", "", nil, err
	}
	files, err := Export(r, genomeID, format)
	if errors.Is(err, ErrUnknownGenome) {
		return "", "", nil, fmt.Errorf("%w: genome %s", api.ErrNotFound, genomeID)
	}
	if err != nil {
		return "", "", nil, fmt.Errorf("%w: %v", api.ErrInvalid, err)
	}
	return Bundle(files)
}
