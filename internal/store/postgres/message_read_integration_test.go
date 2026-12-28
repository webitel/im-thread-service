//go:build integration

package postgres

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/webitel/im-thread-service/internal/domain/model"
)

//	POSTGRES_DSN=postgres://... go test -tags=integration -run MarkRead ./internal/store/postgres/ -count=1 -v

// MessageService.Read tells an already read message from an unknown one by the seq resolved in place.
func TestMarkRead_ResolvesMessageIDInPlace_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	store := NewMessageStatusStore(tx)
	ctx := context.Background()

	author, reader := uuid.New(), uuid.New()
	th := newITThread(t, tx, author, reader)
	msgID, seq := th.message(t, model.MessageTypeText, author, nil)

	_, err := tx.Exec(ctx, `update im_thread.thread set last_seq = $2 where id = $1`, th.id, seq)
	require.NoError(t, err)

	read := func(id uuid.UUID) (*model.ReadReceipt, int) {
		t.Helper()

		receipt := &model.ReadReceipt{DomainID: itDomainID, ThreadID: th.id, MemberID: reader, UpToMessageID: id}
		changes, err := store.MarkRead(ctx, []*model.ReadReceipt{receipt})
		require.NoError(t, err)

		return receipt, len(changes)
	}

	receipt, moved := read(msgID)
	require.Equal(t, 1, moved)
	require.Equal(t, seq, receipt.UpToSeq)

	receipt, moved = read(msgID)
	require.Zero(t, moved, "a repeated read does not move the horizon")
	require.Equal(t, seq, receipt.UpToSeq)

	receipt, moved = read(uuid.New())
	require.Zero(t, moved)
	require.Zero(t, receipt.UpToSeq, "an unknown message leaves the seq unset")

	states, err := store.ReadMemberStates(ctx, itDomainID, reader, []uuid.UUID{th.id})
	require.NoError(t, err)
	require.Equal(t, []model.MemberReadState{{
		ThreadID: th.id, MemberID: th.member[reader], DeliveredUpToSeq: seq, ReadUpToSeq: seq,
	}}, states[th.id])
}
