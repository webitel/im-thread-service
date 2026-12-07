package event

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
)

const ConversationOpenedEvent = "im.thread.conversation.opened"

// ConversationOpened announces that a customer message opened a new
// conversation in a thread.
type ConversationOpened struct {
	ConversationID uuid.UUID `json:"conversation_id"`
	ThreadID       uuid.UUID `json:"thread_id"`
	DomainID       int32     `json:"domain_id"`
	OccurredAt     time.Time `json:"occurred_at"`
}

var _ Base = (*ConversationOpened)(nil)

func (e *ConversationOpened) EventType() string { return ConversationOpenedEvent }

func (e *ConversationOpened) Version() string { return MessageVersionV1 }

func (e *ConversationOpened) RecipientID() uuid.UUID { return e.ThreadID }

func (e *ConversationOpened) MustBeThreadEvent() {}

func (e *ConversationOpened) Topic() string {
	return fmt.Sprintf("im_thread.%s.conversation.opened.%s", e.ThreadID, e.Version())
}

func (e *ConversationOpened) ToOutbox() (OutboxEvent, error) {
	payload, err := json.Marshal(e)
	if err != nil {
		return OutboxEvent{}, err
	}

	return OutboxEvent{
		ID:      uuid.Must(uuid.NewV7()),
		Payload: payload,
		Metadata: map[string]string{
			"event_type": ConversationOpenedEvent,
			"version":    e.Version(),
		},
	}, nil
}
