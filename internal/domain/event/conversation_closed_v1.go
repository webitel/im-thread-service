package event

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
)

const ConversationClosedEvent = "im.thread.conversation.closed"

// ConversationClosed announces that a conversation ended; Reason is its
// close reason.
type ConversationClosed struct {
	ConversationID uuid.UUID `json:"conversation_id"`
	ThreadID       uuid.UUID `json:"thread_id"`
	DomainID       int32     `json:"domain_id"`
	Reason         string    `json:"reason"`
	OccurredAt     time.Time `json:"occurred_at"`
}

var _ Base = (*ConversationClosed)(nil)

func (e *ConversationClosed) EventType() string { return ConversationClosedEvent }

func (e *ConversationClosed) Version() string { return MessageVersionV1 }

func (e *ConversationClosed) RecipientID() uuid.UUID { return e.ThreadID }

func (e *ConversationClosed) MustBeThreadEvent() {}

func (e *ConversationClosed) Topic() string {
	return fmt.Sprintf("im_thread.%s.conversation.closed.%s", e.ThreadID, e.Version())
}

func (e *ConversationClosed) ToOutbox() (OutboxEvent, error) {
	payload, err := json.Marshal(e)
	if err != nil {
		return OutboxEvent{}, err
	}

	return OutboxEvent{
		ID:      uuid.Must(uuid.NewV7()),
		Payload: payload,
		Metadata: map[string]string{
			"event_type": ConversationClosedEvent,
			"version":    e.Version(),
		},
	}, nil
}
