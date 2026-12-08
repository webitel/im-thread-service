package model

import (
	"time"

	"github.com/google/uuid"
)

// ConversationCloseReason says why a conversation ended.
type ConversationCloseReason string

const (
	// ConversationCloseFlowEnd: the owner flow ended normally and no agent remained.
	ConversationCloseFlowEnd ConversationCloseReason = "flow_end"
	// ConversationCloseFlowErr: the owner flow ended with an error and no agent remained.
	ConversationCloseFlowErr ConversationCloseReason = "flow_err"
	// ConversationCloseClientLeave: the customer sent /close.
	ConversationCloseClientLeave ConversationCloseReason = "client_leave"
	// ConversationCloseAgentLeave: the last agent left after the owner flow had ended.
	ConversationCloseAgentLeave ConversationCloseReason = "agent_leave"
	// ConversationCloseFlowLost: the owner flow was lost (node restart, eviction) with no agent left.
	ConversationCloseFlowLost ConversationCloseReason = "flow_lost"
)

// Valid reports whether r is one of the known close reasons.
func (r ConversationCloseReason) Valid() bool {
	switch r {
	case ConversationCloseFlowEnd,
		ConversationCloseFlowErr,
		ConversationCloseClientLeave,
		ConversationCloseAgentLeave,
		ConversationCloseFlowLost:
		return true
	}

	return false
}

// Conversation is one customer session inside a permanent thread: open while
// ClosedAt is nil, at most one open per thread. FirstMessageID is the boundary
// used when a conversation is split; FlowEndedAt marks that the owner flow no
// longer runs and the conversation waits for its agents to leave.
type Conversation struct {
	ID             uuid.UUID                `json:"id" db:"id"`
	DomainID       int                      `json:"domain_id" db:"domain_id"`
	ThreadID       uuid.UUID                `json:"thread_id" db:"thread_id"`
	CreatedAt      time.Time                `json:"created_at" db:"created_at"`
	ClosedAt       *time.Time               `json:"closed_at" db:"closed_at"`
	CloseReason    *ConversationCloseReason `json:"close_reason" db:"close_reason"`
	FirstMessageID uuid.UUID                `json:"first_message_id" db:"first_message_id"`
	FlowEndedAt    *time.Time               `json:"flow_ended_at" db:"flow_ended_at"`
}

// IsOpen reports whether the conversation has not been closed yet.
func (c *Conversation) IsOpen() bool {
	return c.ClosedAt == nil
}
