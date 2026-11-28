package meter

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sync"
)

// Grant is what an attempt token authorizes.
type Grant struct {
	AgentID   string
	AttemptID string
	// BudgetKey defaults to AttemptID.
	BudgetKey string
	// Models restricts which models may be called; empty allows any priced model.
	Models []string
	// Purpose is "attempt" (the default, paid by the agent) or "heldout"
	// (paid by the system).
	Purpose string
}

// Scope returns the metering scope for calls made with this grant.
func (g Grant) Scope() Scope {
	purpose := g.Purpose
	if purpose == "" {
		purpose = "attempt"
	}
	return Scope{Purpose: purpose, AgentID: g.AgentID, AttemptID: g.AttemptID, BudgetKey: g.BudgetKey}
}

func (g Grant) allows(model string) bool {
	if len(g.Models) == 0 {
		return true
	}
	for _, m := range g.Models {
		if m == model {
			return true
		}
	}
	return false
}

// Tokens issues and revokes per-attempt tokens. Only SHA-256 digests of the
// tokens are kept in memory.
type Tokens struct {
	mu sync.RWMutex
	m  map[[sha256.Size]byte]Grant
}

// NewTokens returns an empty token registry.
func NewTokens() *Tokens { return &Tokens{m: map[[sha256.Size]byte]Grant{}} }

// Issue creates a new attempt token (32 random bytes, hex) for g.
func (t *Tokens) Issue(g Grant) (string, error) {
	if g.AgentID == "" || g.AttemptID == "" {
		return "", fmt.Errorf("attempt token needs an agent and an attempt")
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate attempt token: %w", err)
	}
	tok := hex.EncodeToString(raw[:])
	t.mu.Lock()
	t.m[sha256.Sum256([]byte(tok))] = g
	t.mu.Unlock()
	return tok, nil
}

// Lookup returns the grant for a token.
func (t *Tokens) Lookup(tok string) (Grant, bool) {
	if len(tok) != 64 {
		return Grant{}, false
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	g, ok := t.m[sha256.Sum256([]byte(tok))]
	return g, ok
}

// Revoke invalidates a token (when its attempt ends).
func (t *Tokens) Revoke(tok string) {
	t.mu.Lock()
	delete(t.m, sha256.Sum256([]byte(tok)))
	t.mu.Unlock()
}

// RevokeAttempt invalidates every token issued for an attempt.
func (t *Tokens) RevokeAttempt(attemptID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for k, g := range t.m {
		if g.AttemptID == attemptID {
			delete(t.m, k)
		}
	}
}
