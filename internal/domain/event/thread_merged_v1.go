package event

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
)

const ThreadMergedEvent = "im.thread.thread.merged"

// ThreadMerged announces that a direct thread was absorbed into a survivor
// thread by a contact merge (ThreadManagement.MergeContactThreads): the
// absorbed thread is closed and read-only, its history is shown in the
// survivor. Clients of the absorbed thread switch to the survivor.
type ThreadMerged struct {
	SurvivorThreadID uuid.UUID `json:"survivor_thread_id"`
	AbsorbedThreadID uuid.UUID `json:"absorbed_thread_id"`
	DomainID         int32     `json:"domain_id"`
	// ContactID is the authenticated (target) contact the threads were merged for.
	ContactID  uuid.UUID `json:"contact_id"`
	OccurredAt time.Time `json:"occurred_at"`
	// Participants are the absorbed thread's members right before the merge,
	// so delivery fans the event out.
	Participants []uuid.UUID `json:"participants,omitempty"`
}

var _ Base = (*ThreadMerged)(nil)

func (e *ThreadMerged) EventType() string { return ThreadMergedEvent }

func (e *ThreadMerged) Version() string { return MessageVersionV1 }

func (e *ThreadMerged) RecipientID() uuid.UUID { return e.AbsorbedThreadID }

func (e *ThreadMerged) MustBeThreadEvent() {}

// Topic is im_thread.<absorbed_thread_id>.thread.merged.v1.
func (e *ThreadMerged) Topic() string {
	return fmt.Sprintf("im_thread.%s.thread.merged.%s", e.AbsorbedThreadID, e.Version())
}

func (e *ThreadMerged) ToOutbox() (OutboxEvent, error) {
	payload, err := json.Marshal(e)
	if err != nil {
		return OutboxEvent{}, err
	}

	return OutboxEvent{
		ID:      uuid.Must(uuid.NewV7()),
		Payload: payload,
		Metadata: map[string]string{
			"event_type": ThreadMergedEvent,
			"version":    e.Version(),
		},
	}, nil
}
