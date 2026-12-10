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
	// FlowEndedAt is when the owner flow ended while an agent or a transient
	// bot still held the open conversation; the last of them leaving closes it.
	FlowEndedAt *time.Time `json:"flow_ended_at" db:"flow_ended_at"`
}

// IsOpen reports whether the conversation has not been closed yet.
func (c *Conversation) IsOpen() bool {
	return c.ClosedAt == nil
}

// ConversationThread is the thread state a message's conversation is decided
// from, read under the thread lock.
type ConversationThread struct {
	ThreadID uuid.UUID `db:"thread_id"`
	DomainID int       `db:"domain_id"`
	// ConversationID is the thread's open conversation; nil when none is open.
	ConversationID *uuid.UUID `db:"-"`
	// OwnerBotRole is the thread role of the owner bot, active or not; nil
	// without an owner bot.
	OwnerBotRole *ThreadRole `db:"owner_bot_role"`

	SenderIsBot bool `db:"sender_is_bot"`
	// SenderRole is the sender's thread role; nil without an active membership.
	SenderRole *ThreadRole `db:"sender_role"`
	// SenderInvitedBy is the member who added the sender; nil for a founder.
	SenderInvitedBy *uuid.UUID `db:"sender_invited_by"`
}

// HasConversations reports whether the thread keeps conversations: its owner
// bot founded it. A bot added later to a thread founded by people becomes its
// owner bot without being a founder.
func (t *ConversationThread) HasConversations() bool {
	return t.OwnerBotRole != nil && *t.OwnerBotRole == RoleOwner
}

// SenderIsCustomer reports whether the sender is the customer: the human
// founder of the thread, added by nobody.
func (t *ConversationThread) SenderIsCustomer() bool {
	return t.SenderRole != nil && !t.SenderIsBot && *t.SenderRole == RoleOwner && t.SenderInvitedBy == nil
}

// SenderIsAgent reports whether the sender is an agent: a person in the
// thread other than its founders.
func (t *ConversationThread) SenderIsAgent() bool {
	return t.SenderRole != nil && IsAgent(t.SenderIsBot, *t.SenderRole)
}
