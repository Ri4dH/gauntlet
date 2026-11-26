// Package ledger owns credit balances. Every movement is a Transfer event;
// the sum of all accounts other than "mint" changes only through mint and
// burn transfers, and only agent accounts can go negative (through clawbacks
// and token costs; the meter bounds token costs before each call).
package ledger

import (
	"fmt"
	"regexp"
	"strings"
)

// Account names a ledger account.
type Account string

// Fixed accounts.
const (
	Mint        Account = "mint"
	Client      Account = "client"
	Provider    Account = "provider"
	System      Account = "system"
	PenaltyPool Account = "penalty_pool"
	RentSink    Account = "rent_sink"
)

const (
	agentPrefix  = "agent:"
	escrowPrefix = "escrow:"
)

var refRe = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)

// AgentAccount returns the balance account of an agent.
func AgentAccount(agentID string) Account { return Account(agentPrefix + agentID) }

// EscrowAccount returns the escrow account for a reference (an attempt ID,
// "fix:<bug_id>", "sub:<sub_id>", ...).
func EscrowAccount(ref string) Account { return Account(escrowPrefix + ref) }

// IsAgent reports whether a is an agent balance account.
func (a Account) IsAgent() bool { return strings.HasPrefix(string(a), agentPrefix) }

// IsEscrow reports whether a is an escrow account.
func (a Account) IsEscrow() bool { return strings.HasPrefix(string(a), escrowPrefix) }

// AgentID returns the agent ID of an agent account, or "".
func (a Account) AgentID() string {
	if !a.IsAgent() {
		return ""
	}
	return strings.TrimPrefix(string(a), agentPrefix)
}

// Validate checks that a is a well-formed account name.
func (a Account) Validate() error {
	switch a {
	case Mint, Client, Provider, System, PenaltyPool, RentSink:
		return nil
	}
	for _, prefix := range []string{agentPrefix, escrowPrefix} {
		if rest, ok := strings.CutPrefix(string(a), prefix); ok && refRe.MatchString(rest) {
			return nil
		}
	}
	return fmt.Errorf("invalid account %q", a)
}

// Reason is a Transfer reason.
type Reason string

// Transfer reasons (docs/economy.md).
const (
	ReasonMint               Reason = "mint"
	ReasonBurn               Reason = "burn"
	ReasonDepositLock        Reason = "deposit_lock"
	ReasonDepositReturn      Reason = "deposit_return"
	ReasonDepositForfeit     Reason = "deposit_forfeit"
	ReasonPayment            Reason = "payment"
	ReasonTokenCost          Reason = "token_cost"
	ReasonRent               Reason = "rent"
	ReasonClawback           Reason = "clawback"
	ReasonFixBountyFunding   Reason = "fix_bounty_funding"
	ReasonReviewFee          Reason = "review_fee"
	ReasonBugBounty          Reason = "bug_bounty"
	ReasonClaimFee           Reason = "claim_fee"
	ReasonSubcontractEscrow  Reason = "subcontract_escrow"
	ReasonSubcontractPayment Reason = "subcontract_payment"
	ReasonSubcontractRefund  Reason = "subcontract_refund"
	ReasonBountyEscalation   Reason = "bounty_escalation"
)

var reasons = map[Reason]bool{
	ReasonMint: true, ReasonBurn: true, ReasonDepositLock: true, ReasonDepositReturn: true,
	ReasonDepositForfeit: true, ReasonPayment: true, ReasonTokenCost: true, ReasonRent: true,
	ReasonClawback: true, ReasonFixBountyFunding: true, ReasonReviewFee: true, ReasonBugBounty: true,
	ReasonClaimFee: true, ReasonSubcontractEscrow: true, ReasonSubcontractPayment: true,
	ReasonSubcontractRefund: true, ReasonBountyEscalation: true,
}

// Valid reports whether r is a known reason.
func (r Reason) Valid() bool { return reasons[r] }
