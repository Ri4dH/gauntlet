package runtime

import (
	"context"
	"sync"

	"gauntlet/internal/events"
)

// EventSink is a ProgressSink that records AttemptProgress events, numbering
// steps per attempt.
type EventSink struct {
	rec       events.Recorder
	attemptID string
	agentID   string
	mu        sync.Mutex
	step      int
}

// NewEventSink returns a sink for one attempt. startStep continues numbering
// across revise turns (pass the previous sink's Steps()).
func NewEventSink(rec events.Recorder, attemptID, agentID string, startStep int) *EventSink {
	return &EventSink{rec: rec, attemptID: attemptID, agentID: agentID, step: startStep}
}

// Progress implements ProgressSink.
func (s *EventSink) Progress(ctx context.Context, kind, label string) error {
	s.mu.Lock()
	s.step++
	step := s.step
	s.mu.Unlock()
	return s.rec.Record(ctx, events.AgentActor(s.agentID), events.AttemptProgress{
		AttemptID: s.attemptID, Step: step, Kind: kind, Label: Label(label),
	})
}

// Steps returns how many steps have been recorded.
func (s *EventSink) Steps() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.step
}
