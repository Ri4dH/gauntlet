package builtin

import (
	"gauntlet/internal/llm"
	"gauntlet/internal/meter"
	"gauntlet/internal/runtime"
)

// MeteredClients returns a ClientFactory that meters every call: attempts
// are billed to the agent with purpose "attempt" against the attempt's
// budget, review sessions with purpose "review" against the session budget
// (runtime.ReviewBudgetKey).
func MeteredClients(m *meter.Meter, inner llm.Client) ClientFactory {
	return func(spec runtime.AttemptSpec) llm.Client {
		scope := meter.Scope{Purpose: "attempt", AgentID: spec.AgentID, AttemptID: spec.AttemptID}
		if spec.Mode == runtime.ModeReview {
			scope = meter.Scope{Purpose: "review", AgentID: spec.AgentID, AttemptID: spec.AttemptID,
				BudgetKey: runtime.ReviewBudgetKey(spec.AttemptID, spec.AgentID)}
		}
		return m.Client(inner, scope)
	}
}
