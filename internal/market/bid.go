package market

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"gauntlet/internal/events"
	"gauntlet/internal/evolution"
	"gauntlet/internal/ledger"
	"gauntlet/internal/llm"
	"gauntlet/internal/meter"
)

// Bidder is one agent as seen by the bidding step.
type Bidder struct {
	ID      string
	Name    string
	Genome  evolution.Genome
	Balance int64
	Stats   AgentStats
}

// Bid is a valid bid.
type Bid struct {
	TicketID   string
	AgentID    string
	Price      int64
	Confidence float64
	EstTokens  int64
}

// ClientFor returns the LLM client for an agent's bid calls; it must be
// metered with purpose "bid" and billed to the agent.
type ClientFor func(agentID string) llm.Client

// bidResponse is the JSON the model must return.
type bidResponse struct {
	Bid        *bool    `json:"bid"`
	Price      *int64   `json:"price"`
	Confidence *float64 `json:"confidence"`
	EstTokens  *int64   `json:"est_tokens"`
	Rationale  *string  `json:"rationale"`
}

// BidPrompt builds the bid system and user prompts (docs/economy.md).
func (m *Market) BidPrompt(t Ticket, b Bidder, modelAvgCallCost int64) (system, user string) {
	system = fmt.Sprintf(`You are %s, a coding agent in a competitive marketplace. You pay for your own tokens.
You are paid your bid price only if your work passes hidden tests and review. If you fail you lose a
deposit of %s%% of your price. Decide whether to bid on this ticket.
Respond with JSON only: {"bid": bool, "price": int, "confidence": number 0..1, "est_tokens": int, "rationale": string ≤ 200 chars}`,
		b.Name, strconv.FormatFloat(m.cfg.DepositRatio*100, 'f', -1, 64))
	avg := "unknown"
	if modelAvgCallCost > 0 {
		avg = strconv.FormatInt(modelAvgCallCost, 10)
	}
	user = fmt.Sprintf(`Ticket %s (difficulty %d/5, bounty %d credits): %s
%s
Your stats: balance %d, merged %d, attempts %d, escaped bugs %d, avg cost per merged ticket %d.
Your bid strategy: markup %s, minimum confidence %s.
1 credit = $0.0001. Typical cost per call with your model: %s credits.`,
		t.ID, t.Difficulty, t.Bounty, t.Title, strings.TrimSpace(t.Description),
		b.Balance, b.Stats.Merged, b.Stats.Attempts, b.Stats.EscapedBugs, b.Stats.AvgCostPerMerged(),
		strconv.FormatFloat(b.Genome.BidStrategy.Markup, 'f', -1, 64),
		strconv.FormatFloat(b.Genome.BidStrategy.MinConfidence, 'f', -1, 64), avg)
	return system, user
}

// Eligible reports whether an agent may bid on a ticket: its balance covers
// the deposit at the lowest allowed price.
func (m *Market) Eligible(t Ticket, b Bidder) bool { return b.Balance >= m.MinDeposit(t.Bounty) }

// RequestBid asks one agent to bid on one ticket and records BidSubmitted or
// BidDeclined. It returns the bid and whether it is valid. Model or meter
// failures decline the bid rather than failing the round.
func (m *Market) RequestBid(ctx context.Context, client llm.Client, t Ticket, b Bidder, modelAvgCallCost int64) (Bid, bool, error) {
	system, user := m.BidPrompt(t, b, modelAvgCallCost)
	resp, err := client.Complete(ctx, llm.Request{
		Model: b.Genome.Model, System: system, MaxTokens: m.cfg.BidMaxOutputTokens,
		Messages: []llm.Message{{Role: llm.RoleUser, Content: []llm.Block{llm.TextBlock(user)}}},
		Meta:     map[string]string{llm.MetaTicketID: t.ID, llm.MetaBounty: strconv.FormatInt(t.Bounty, 10)},
	})
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return Bid{}, false, err
		}
		reason := "invalid"
		if errors.Is(err, meter.ErrBudgetExhausted) {
			reason = "unaffordable"
		}
		return Bid{}, false, m.decline(ctx, t.ID, b.ID, reason)
	}
	bid, reason := m.parseBid(resp.Text(), t, b)
	if reason != "" {
		return Bid{}, false, m.decline(ctx, t.ID, b.ID, reason)
	}
	rationale := bid.rationale
	if r := []rune(rationale); len(r) > 200 {
		rationale = string(r[:200])
	}
	err = m.rec.Record(ctx, events.AgentActor(b.ID), events.BidSubmitted{TicketID: t.ID, AgentID: b.ID,
		Price: bid.Price, Confidence: bid.Confidence, EstTokens: bid.EstTokens, Rationale: rationale})
	return bid.Bid, true, err
}

type parsedBid struct {
	Bid
	rationale string
}

// parseBid validates the model's answer. It returns a decline reason
// (invalid, no_bid, low_confidence, unaffordable) or "".
func (m *Market) parseBid(text string, t Ticket, b Bidder) (parsedBid, string) {
	var r bidResponse
	dec := json.NewDecoder(bytes.NewReader([]byte(extractJSON(text))))
	if err := dec.Decode(&r); err != nil || r.Bid == nil {
		return parsedBid{}, "invalid"
	}
	if !*r.Bid {
		return parsedBid{}, "no_bid"
	}
	if r.Price == nil || r.Confidence == nil || r.EstTokens == nil {
		return parsedBid{}, "invalid"
	}
	price, conf, est := *r.Price, *r.Confidence, *r.EstTokens
	if price < ledger.CeilMul(m.cfg.MinPriceRatio, t.Bounty) || price > t.Bounty || conf < 0 || conf > 1 || est <= 0 {
		return parsedBid{}, "invalid"
	}
	if conf < b.Genome.BidStrategy.MinConfidence {
		return parsedBid{}, "low_confidence"
	}
	if b.Balance < m.Deposit(price) {
		return parsedBid{}, "unaffordable"
	}
	p := parsedBid{Bid: Bid{TicketID: t.ID, AgentID: b.ID, Price: price, Confidence: conf, EstTokens: est}}
	if r.Rationale != nil {
		p.rationale = *r.Rationale
	}
	return p, ""
}

// extractJSON tolerates a Markdown code fence or text around one JSON object.
func extractJSON(s string) string {
	s = strings.TrimSpace(s)
	start, end := strings.Index(s, "{"), strings.LastIndex(s, "}")
	if start < 0 || end < start {
		return s
	}
	return s[start : end+1]
}

func (m *Market) decline(ctx context.Context, ticketID, agentID, reason string) error {
	return m.rec.Record(ctx, events.AgentActor(agentID), events.BidDeclined{TicketID: ticketID, AgentID: agentID, Reason: reason})
}

// CollectBids asks every eligible bidder about every open ticket, in a fixed
// order (tickets as given, bidders by ID) so event logs are deterministic.
func (m *Market) CollectBids(ctx context.Context, clients ClientFor, tickets []Ticket, bidders []Bidder, stats *Stats) ([]Bid, error) {
	ordered := append([]Bidder(nil), bidders...)
	for i := 1; i < len(ordered); i++ {
		for j := i; j > 0 && ordered[j].ID < ordered[j-1].ID; j-- {
			ordered[j], ordered[j-1] = ordered[j-1], ordered[j]
		}
	}
	var bids []Bid
	for _, t := range tickets {
		for _, b := range ordered {
			// Each bid costs tokens, so use the balance as it is now.
			b.Balance = m.ledger.Balance(ledger.AgentAccount(b.ID))
			if !m.Eligible(t, b) {
				continue
			}
			avg := int64(0)
			if stats != nil {
				avg = stats.ModelAvgCallCost(b.Genome.Model)
			}
			bid, ok, err := m.RequestBid(ctx, clients(b.ID), t, b, avg)
			if err != nil {
				return nil, err
			}
			if ok {
				bids = append(bids, bid)
			}
		}
	}
	return bids, nil
}
