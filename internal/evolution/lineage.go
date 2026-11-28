package evolution

import (
	"encoding/json"
	"sort"

	"gauntlet/internal/events"
)

// LineageNode is one genome in the lineage DAG.
type LineageNode struct {
	ID             string        `json:"id"`
	Model          string        `json:"model"`
	GenerationBorn int           `json:"generation_born"`
	Parents        []string      `json:"parents"`
	Fitness        map[int]int64 `json:"fitness"` // generation -> fitness of its agent(s), summed
	EliminatedAt   int           `json:"eliminated_at,omitempty"`
	Agents         []string      `json:"agents"`
}

// LineageEdge goes from a parent genome to a child genome.
type LineageEdge struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// Lineage is a projection of AgentSpawned, GenomeBred, AgentEliminated and
// GenerationEnded (docs/evolution.md, "Lineage").
type Lineage struct {
	Nodes      map[string]*LineageNode
	agentGene  map[string]string
	edges      map[LineageEdge]bool
	generation int
}

// NewLineage returns an empty lineage.
func NewLineage() *Lineage {
	return &Lineage{Nodes: map[string]*LineageNode{}, agentGene: map[string]string{}, edges: map[LineageEdge]bool{}}
}

func (l *Lineage) node(id string) *LineageNode {
	n := l.Nodes[id]
	if n == nil {
		n = &LineageNode{ID: id, Parents: []string{}, Fitness: map[int]int64{}, Agents: []string{}}
		l.Nodes[id] = n
	}
	return n
}

// Apply folds one event.
func (l *Lineage) Apply(e events.Event) error {
	switch e.Type {
	case "GenerationStarted", "AgentSpawned", "GenomeBred", "AgentEliminated", "GenerationEnded":
	default:
		return nil
	}
	p, err := e.Decode()
	if err != nil {
		return err
	}
	switch v := p.(type) {
	case *events.GenerationStarted:
		l.generation = v.Generation
	case *events.AgentSpawned:
		var g Genome
		if err := json.Unmarshal(v.Genome, &g); err != nil {
			return err
		}
		n := l.node(v.GenomeID)
		n.Model, n.GenerationBorn = g.Model, g.GenerationBorn
		if len(n.Parents) == 0 {
			n.Parents = append([]string{}, v.ParentGenomeIDs...)
		}
		n.Agents = append(n.Agents, v.AgentID)
		l.agentGene[v.AgentID] = v.GenomeID
		for _, par := range n.Parents {
			if par != n.ID {
				l.edges[LineageEdge{From: par, To: n.ID}] = true
			}
		}
	case *events.GenomeBred:
		n := l.node(v.GenomeID)
		n.Parents = append([]string{}, v.ParentGenomeIDs...)
		for _, par := range n.Parents {
			l.edges[LineageEdge{From: par, To: n.ID}] = true
		}
	case *events.AgentEliminated:
		if id, ok := l.agentGene[v.AgentID]; ok && l.Nodes[id].EliminatedAt == 0 {
			l.Nodes[id].EliminatedAt = l.generation
		}
	case *events.GenerationEnded:
		for agent, f := range v.Stats.AgentFitness {
			if id, ok := l.agentGene[agent]; ok {
				l.Nodes[id].Fitness[v.Generation] += f
			}
		}
	}
	return nil
}

// Edges returns the parent -> child edges, sorted.
func (l *Lineage) Edges() []LineageEdge {
	out := make([]LineageEdge, 0, len(l.edges))
	for e := range l.edges {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].From != out[j].From {
			return out[i].From < out[j].From
		}
		return out[i].To < out[j].To
	})
	return out
}

// Root returns the seed genome reached by always following the first parent.
func (l *Lineage) Root(genomeID string) string {
	seen := map[string]bool{}
	id := genomeID
	for !seen[id] {
		seen[id] = true
		n := l.Nodes[id]
		if n == nil || len(n.Parents) == 0 || n.Parents[0] == id {
			return id
		}
		id = n.Parents[0]
	}
	return id
}

// GenomeOf returns the genome ID of an agent.
func (l *Lineage) GenomeOf(agentID string) (string, bool) {
	id, ok := l.agentGene[agentID]
	return id, ok
}
