package event

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestThreadMerged_TopicAndPayload(t *testing.T) {
	t.Parallel()

	survivor, absorbed, contact := uuid.New(), uuid.New(), uuid.New()
	e := &ThreadMerged{
		SurvivorThreadID: survivor,
		AbsorbedThreadID: absorbed,
		DomainID:         1,
		ContactID:        contact,
		OccurredAt:       time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC),
		Participants:     []uuid.UUID{contact},
	}

	assert.Equal(t, "im_thread."+absorbed.String()+".thread.merged.v1", e.Topic())

	out, err := e.ToOutbox()
	require.NoError(t, err)
	assert.Equal(t, ThreadMergedEvent, out.Metadata["event_type"])
	assert.Equal(t, "v1", out.Metadata["version"])

	var payload map[string]any
	require.NoError(t, json.Unmarshal(out.Payload, &payload))
	assert.Equal(t, map[string]any{
		"survivor_thread_id": survivor.String(),
		"absorbed_thread_id": absorbed.String(),
		"domain_id":          float64(1),
		"contact_id":         contact.String(),
		"occurred_at":        "2026-12-09T10:00:00Z",
		"participants":       []any{contact.String()},
	}, payload)
}
