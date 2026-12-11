package model

import (
	"time"

	"github.com/google/uuid"

	"github.com/webitel/im-thread-service/internal/domain/event"
)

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
	// ConversationCloseReasonThreadMerged: the thread was absorbed into another one by a contact merge.
	ConversationCloseReasonThreadMerged ConversationCloseReason = "thread_merged"
)

// Conversation is one customer session of a thread; at most one is open at a time.
type Conversation struct {
	ID          uuid.UUID                `json:"id" db:"id"`
	DomainID    int                      `json:"domain_id" db:"domain_id"`
	ThreadID    uuid.UUID                `json:"thread_id" db:"thread_id"`
	CreatedAt   time.Time                `json:"created_at" db:"created_at"`
	ClosedAt    *time.Time               `json:"closed_at" db:"closed_at"`
	CloseReason *ConversationCloseReason `json:"close_reason" db:"close_reason"`
	// FlowEndedAt is set when the owner flow ended while someone still held the conversation.
	FlowEndedAt *time.Time `json:"flow_ended_at" db:"flow_ended_at"`
}

func (c *Conversation) OpenedEventV1() *event.ConversationOpened {
	return &event.ConversationOpened{
		ConversationID: c.ID,
		ThreadID:       c.ThreadID,
		DomainID:       int64(c.DomainID),
		OccurredAt:     c.CreatedAt,
	}
}

func (c *Conversation) ClosedEventV1() *event.ConversationClosed {
	var (
		occuredAt   time.Time
		closeReason = new(string)
	)

	if c.CloseReason != nil {
		r := string(*c.CloseReason)

		closeReason = &r
	}

	if c.ClosedAt != nil {
		occuredAt = *c.ClosedAt
	}

	return &event.ConversationClosed{
		ConversationID: c.ID,
		ThreadID:       c.ThreadID,
		DomainID:       int64(c.DomainID),
		Reason:         *closeReason,
		OccurredAt:     occuredAt,
	}
}

func (c *Conversation) IsOpen() bool {
	return c.ClosedAt == nil
}

// ConversationThread is the thread state read under the thread lock.
type ConversationThread struct {
	ThreadID       uuid.UUID  `db:"thread_id"`
	DomainID       int        `db:"domain_id"`
	ConversationID *uuid.UUID `db:"-"`
	// OwnerBotRole is read whether the owner bot is active or not.
	OwnerBotRole *ThreadRole `db:"owner_bot_role"`

	SenderIsBot bool `db:"sender_is_bot"`
	// SenderRole is the sender's thread role; nil without an active membership.
	SenderRole *ThreadRole `db:"sender_role"`
	// SenderInvitedBy is the member who added the sender; nil for a founder.
	SenderInvitedBy *uuid.UUID `db:"sender_invited_by"`
}

// HasConversations reports whether the owner bot founded the thread; one added later does not.
func (t *ConversationThread) HasConversations() bool {
	return t.OwnerBotRole != nil && *t.OwnerBotRole == RoleOwner
}

// SenderIsCustomer: the human founder of the thread, added by nobody.
func (t *ConversationThread) SenderIsCustomer() bool {
	return t.SenderRole != nil && !t.SenderIsBot && *t.SenderRole == RoleOwner && t.SenderInvitedBy == nil
}

func (t *ConversationThread) SenderIsAgent() bool {
	return t.SenderRole != nil && IsAgent(t.SenderIsBot, *t.SenderRole)
}

type ConversationFlowLost struct {
	ConversationID string
	MemberID       string
	ThreadID       string
}
