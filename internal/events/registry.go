package events

import "sort"

// registry maps every canonical event type to a factory for its payload.
var registry = map[string]func() Payload{}

func register[T Payload](name string, newT func() T) {
	registry[name] = func() Payload { return newT() }
}

func init() {
	register("SeasonStarted", func() *SeasonStarted { return &SeasonStarted{} })
	register("SeasonEnded", func() *SeasonEnded { return &SeasonEnded{} })
	register("GenerationStarted", func() *GenerationStarted { return &GenerationStarted{} })
	register("GenerationEnded", func() *GenerationEnded { return &GenerationEnded{} })
	register("RoundStarted", func() *RoundStarted { return &RoundStarted{} })
	register("RoundEnded", func() *RoundEnded { return &RoundEnded{} })
	register("AgentSpawned", func() *AgentSpawned { return &AgentSpawned{} })
	register("GenomeBred", func() *GenomeBred { return &GenomeBred{} })
	register("AgentBankrupt", func() *AgentBankrupt { return &AgentBankrupt{} })
	register("AgentEliminated", func() *AgentEliminated { return &AgentEliminated{} })
	register("TicketCreated", func() *TicketCreated { return &TicketCreated{} })
	register("TicketOpened", func() *TicketOpened { return &TicketOpened{} })
	register("BountyEscalated", func() *BountyEscalated { return &BountyEscalated{} })
	register("TicketUnassignable", func() *TicketUnassignable { return &TicketUnassignable{} })
	register("TicketReopened", func() *TicketReopened { return &TicketReopened{} })
	register("TicketMerged", func() *TicketMerged { return &TicketMerged{} })
	register("BidSubmitted", func() *BidSubmitted { return &BidSubmitted{} })
	register("BidDeclined", func() *BidDeclined { return &BidDeclined{} })
	register("AuctionResolved", func() *AuctionResolved { return &AuctionResolved{} })
	register("Transfer", func() *Transfer { return &Transfer{} })
	register("AttemptStarted", func() *AttemptStarted { return &AttemptStarted{} })
	register("AttemptProgress", func() *AttemptProgress { return &AttemptProgress{} })
	register("AttemptSubmitted", func() *AttemptSubmitted { return &AttemptSubmitted{} })
	register("AttemptFailed", func() *AttemptFailed { return &AttemptFailed{} })
	register("AttemptCancelled", func() *AttemptCancelled { return &AttemptCancelled{} })
	register("TokensMetered", func() *TokensMetered { return &TokensMetered{} })
	register("BudgetRefused", func() *BudgetRefused { return &BudgetRefused{} })
	register("StaticCheckFailed", func() *StaticCheckFailed { return &StaticCheckFailed{} })
	register("GateRun", func() *GateRun { return &GateRun{} })
	register("ReviewAssigned", func() *ReviewAssigned { return &ReviewAssigned{} })
	register("ReviewSubmitted", func() *ReviewSubmitted { return &ReviewSubmitted{} })
	register("BugClaimSubmitted", func() *BugClaimSubmitted { return &BugClaimSubmitted{} })
	register("BugClaimVerified", func() *BugClaimVerified { return &BugClaimVerified{} })
	register("BugClaimRejected", func() *BugClaimRejected { return &BugClaimRejected{} })
	register("MergeConflict", func() *MergeConflict { return &MergeConflict{} })
	register("MergeSucceeded", func() *MergeSucceeded { return &MergeSucceeded{} })
	register("RegressionRun", func() *RegressionRun { return &RegressionRun{} })
	register("FlakyTestDetected", func() *FlakyTestDetected { return &FlakyTestDetected{} })
	register("EscapedBugDetected", func() *EscapedBugDetected { return &EscapedBugDetected{} })
	register("BugAttributed", func() *BugAttributed { return &BugAttributed{} })
	register("SubcontractPosted", func() *SubcontractPosted { return &SubcontractPosted{} })
	register("SubcontractAwarded", func() *SubcontractAwarded { return &SubcontractAwarded{} })
	register("SubcontractSettled", func() *SubcontractSettled { return &SubcontractSettled{} })
	register("HeldoutResult", func() *HeldoutResult { return &HeldoutResult{} })
	register("UserRequestReceived", func() *UserRequestReceived { return &UserRequestReceived{} })
	register("TicketDraftProposed", func() *TicketDraftProposed { return &TicketDraftProposed{} })
	register("UserDecision", func() *UserDecision { return &UserDecision{} })
	register("UserBugReport", func() *UserBugReport { return &UserBugReport{} })
}

// Types returns every registered event type, sorted.
func Types() []string {
	out := make([]string, 0, len(registry))
	for t := range registry {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}
