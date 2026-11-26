// EventType methods for every payload; keep in sync with registry.go (registry_test.go checks this).

package events

// EventType implements Payload.
func (SeasonStarted) EventType() string { return "SeasonStarted" }

// EventType implements Payload.
func (SeasonEnded) EventType() string { return "SeasonEnded" }

// EventType implements Payload.
func (GenerationStarted) EventType() string { return "GenerationStarted" }

// EventType implements Payload.
func (GenerationEnded) EventType() string { return "GenerationEnded" }

// EventType implements Payload.
func (RoundStarted) EventType() string { return "RoundStarted" }

// EventType implements Payload.
func (RoundEnded) EventType() string { return "RoundEnded" }

// EventType implements Payload.
func (AgentSpawned) EventType() string { return "AgentSpawned" }

// EventType implements Payload.
func (GenomeBred) EventType() string { return "GenomeBred" }

// EventType implements Payload.
func (AgentBankrupt) EventType() string { return "AgentBankrupt" }

// EventType implements Payload.
func (AgentEliminated) EventType() string { return "AgentEliminated" }

// EventType implements Payload.
func (TicketCreated) EventType() string { return "TicketCreated" }

// EventType implements Payload.
func (TicketOpened) EventType() string { return "TicketOpened" }

// EventType implements Payload.
func (BountyEscalated) EventType() string { return "BountyEscalated" }

// EventType implements Payload.
func (TicketUnassignable) EventType() string { return "TicketUnassignable" }

// EventType implements Payload.
func (TicketReopened) EventType() string { return "TicketReopened" }

// EventType implements Payload.
func (TicketMerged) EventType() string { return "TicketMerged" }

// EventType implements Payload.
func (BidSubmitted) EventType() string { return "BidSubmitted" }

// EventType implements Payload.
func (BidDeclined) EventType() string { return "BidDeclined" }

// EventType implements Payload.
func (AuctionResolved) EventType() string { return "AuctionResolved" }

// EventType implements Payload.
func (Transfer) EventType() string { return "Transfer" }

// EventType implements Payload.
func (AttemptStarted) EventType() string { return "AttemptStarted" }

// EventType implements Payload.
func (AttemptProgress) EventType() string { return "AttemptProgress" }

// EventType implements Payload.
func (AttemptSubmitted) EventType() string { return "AttemptSubmitted" }

// EventType implements Payload.
func (AttemptFailed) EventType() string { return "AttemptFailed" }

// EventType implements Payload.
func (AttemptCancelled) EventType() string { return "AttemptCancelled" }

// EventType implements Payload.
func (TokensMetered) EventType() string { return "TokensMetered" }

// EventType implements Payload.
func (BudgetRefused) EventType() string { return "BudgetRefused" }

// EventType implements Payload.
func (StaticCheckFailed) EventType() string { return "StaticCheckFailed" }

// EventType implements Payload.
func (GateRun) EventType() string { return "GateRun" }

// EventType implements Payload.
func (ReviewAssigned) EventType() string { return "ReviewAssigned" }

// EventType implements Payload.
func (ReviewSubmitted) EventType() string { return "ReviewSubmitted" }

// EventType implements Payload.
func (BugClaimSubmitted) EventType() string { return "BugClaimSubmitted" }

// EventType implements Payload.
func (BugClaimVerified) EventType() string { return "BugClaimVerified" }

// EventType implements Payload.
func (BugClaimRejected) EventType() string { return "BugClaimRejected" }

// EventType implements Payload.
func (MergeConflict) EventType() string { return "MergeConflict" }

// EventType implements Payload.
func (MergeSucceeded) EventType() string { return "MergeSucceeded" }

// EventType implements Payload.
func (RegressionRun) EventType() string { return "RegressionRun" }

// EventType implements Payload.
func (FlakyTestDetected) EventType() string { return "FlakyTestDetected" }

// EventType implements Payload.
func (EscapedBugDetected) EventType() string { return "EscapedBugDetected" }

// EventType implements Payload.
func (BugAttributed) EventType() string { return "BugAttributed" }

// EventType implements Payload.
func (SubcontractPosted) EventType() string { return "SubcontractPosted" }

// EventType implements Payload.
func (SubcontractAwarded) EventType() string { return "SubcontractAwarded" }

// EventType implements Payload.
func (SubcontractSettled) EventType() string { return "SubcontractSettled" }

// EventType implements Payload.
func (HeldoutResult) EventType() string { return "HeldoutResult" }

// EventType implements Payload.
func (UserRequestReceived) EventType() string { return "UserRequestReceived" }

// EventType implements Payload.
func (TicketDraftProposed) EventType() string { return "TicketDraftProposed" }

// EventType implements Payload.
func (UserDecision) EventType() string { return "UserDecision" }

// EventType implements Payload.
func (UserBugReport) EventType() string { return "UserBugReport" }
