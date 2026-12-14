//go:build integration

package postgres

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/domain/shared"
)

//	POSTGRES_DSN=postgres://... go test -tags=integration -run EditMessage ./internal/store/postgres/ -count=1 -v

// TestEditMessage_ReturnsSeq_Integration pins that an edit hands back the
// message's per-thread seq, which the edited event carries to clients.
func TestEditMessage_ReturnsSeq_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	store := NewMessageStore(tx)
	ctx := context.Background()

	author, recipient := uuid.New(), uuid.New()
	th := newITThread(t, tx, author, recipient)

	th.message(t, model.MessageTypeText, recipient, nil)
	msgID, seq := th.message(t, model.MessageTypeText, author, nil)
	th.message(t, model.MessageTypeText, recipient, nil)

	edit := func(body string) *model.Message {
		t.Helper()

		edited, err := store.EditMessage(ctx, &model.Message{
			ID:   msgID,
			From: shared.Peer{ID: author, Type: shared.PeerContact},
			Body: body,
		})
		require.NoError(t, err)

		return edited
	}

	first := edit("synthetic edit 1")
	require.Equal(t, seq, first.Seq)
	require.Equal(t, th.id, first.ThreadID)
	require.Equal(t, int32(2), first.Version)

	// A later edit keeps the seq: edits never move a message in the timeline.
	second := edit("synthetic edit 2")
	require.Equal(t, seq, second.Seq)
	require.Equal(t, int32(3), second.Version)
}

// A row with no seq (the column is nullable) is still editable; the event then
// goes out without seq instead of the edit failing.
func TestEditMessage_NullSeq_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	store := NewMessageStore(tx)
	ctx := context.Background()

	author := uuid.New()
	th := newITThread(t, tx, author)
	msgID, _ := th.message(t, model.MessageTypeText, author, nil)

	_, err := tx.Exec(ctx, `update im_message.messages set seq = null where id = $1`, msgID)
	require.NoError(t, err)

	edited, err := store.EditMessage(ctx, &model.Message{
		ID:   msgID,
		From: shared.Peer{ID: author, Type: shared.PeerContact},
		Body: "synthetic edit",
	})
	require.NoError(t, err)
	require.Zero(t, edited.Seq)
}
