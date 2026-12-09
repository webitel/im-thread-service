package model

import (
	"time"

	"github.com/google/uuid"
)

// ConversationCloseReason says why a conversation ended.
type ConversationCloseReason string

const (
	// ConversationCloseReasonFlowEnd: the owner flow ended normally and no agent remained.
	ConversationCloseReasonFlowEnd ConversationCloseReason = "flow_end"
	// ConversationCloseReasonFlowErr: the owner flow ended with an error and no agent remained.
	ConversationCloseReasonFlowErr ConversationCloseReason = "flow_err"
	// ConversationCloseReasonClientLeave: the customer sent /close.
	ConversationCloseReasonClientLeave ConversationCloseReason = "client_leave"
	// ConversationCloseReasonAgentLeave: the last agent left after the owner flow had ended.
	ConversationCloseReasonAgentLeave ConversationCloseReason = "agent_leave"
	// ConversationCloseReasonFlowLost: the owner flow was lost (node restart, eviction) with no agent left.
	ConversationCloseReasonFlowLost ConversationCloseReason = "flow_lost"
)

// Conversation is one customer session inside a permanent thread; a thread
// has at most one open conversation.
type Conversation struct {
	ID          uuid.UUID                `json:"id" db:"id"`
	DomainID    int                      `json:"domain_id" db:"domain_id"`
	ThreadID    uuid.UUID                `json:"thread_id" db:"thread_id"`
	CreatedAt   time.Time                `json:"created_at" db:"created_at"`
	ClosedAt    *time.Time               `json:"closed_at" db:"closed_at"`
	CloseReason *ConversationCloseReason `json:"close_reason" db:"close_reason"`
}

// IsOpen reports whether the conversation has not been closed yet.
func (c *Conversation) IsOpen() bool {
	return c.ClosedAt == nil
}
