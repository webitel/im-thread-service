//go:build integration

package postgres

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/store"
)

// Integration tests for the conversation store against the real im_* schema,
// in one transaction that is always rolled back; all data is synthetic.
//
//	POSTGRES_DSN=postgres://... go test -tags=integration -run Conversation ./internal/store/postgres/ -count=1 -v

func TestConversationStore_Lifecycle_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	ctx := t.Context()
	th := newITThread(t, tx, uuid.New())
	s := NewConversationStore(tx)
	domainID := int(itDomainID)

	_, err := s.FindOpen(ctx, th.id, domainID)
	require.ErrorIs(t, err, store.ErrConversationNotFound, "a new thread has no open conversation")

	a, err := s.Open(ctx, &model.Conversation{ThreadID: th.id, DomainID: domainID})
	require.NoError(t, err)
	require.NotEqual(t, uuid.Nil, a.ID, "the database generates the id")
	assert.True(t, a.IsOpen())
	assert.Equal(t, domainID, a.DomainID)

	open, err := s.FindOpen(ctx, th.id, domainID)
	require.NoError(t, err)
	assert.Equal(t, a.ID, open.ID)

	closed, err := s.Close(ctx, a.ID, domainID, model.ConversationCloseReasonFlowEnd)
	require.NoError(t, err)
	require.NotNil(t, closed)
	require.NotNil(t, closed.ClosedAt)
	assert.Equal(t, model.ConversationCloseReasonFlowEnd, *closed.CloseReason)

	_, err = s.Close(ctx, a.ID, domainID, model.ConversationCloseReasonClientLeave)
	require.ErrorIs(t, err, store.ErrConversationNotFound, "closing twice is a no-op")

	got, err := s.Get(ctx, a.ID, domainID)
	require.NoError(t, err)
	assert.Equal(t, model.ConversationCloseReasonFlowEnd, *got.CloseReason, "the second close keeps the first reason")

	_, err = s.FindOpen(ctx, th.id, domainID)
	require.ErrorIs(t, err, store.ErrConversationNotFound, "no open conversation after close")

	wantID := uuid.New()
	b, err := s.Open(ctx, &model.Conversation{ID: wantID, ThreadID: th.id, DomainID: domainID})
	require.NoError(t, err)
	assert.Equal(t, wantID, b.ID, "a caller-chosen id is kept")
}

func TestConversationStore_OneOpenPerThread_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	ctx := t.Context()
	th := newITThread(t, tx, uuid.New())
	s := NewConversationStore(tx)

	_, err := s.Open(ctx, &model.Conversation{ThreadID: th.id, DomainID: int(itDomainID)})
	require.NoError(t, err)

	_, err = s.Open(ctx, &model.Conversation{ThreadID: th.id, DomainID: int(itDomainID)})
	require.Error(t, err, "the database refuses a second open conversation")
}

func TestConversationStore_DomainIsolation_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	ctx := t.Context()
	th := newITThread(t, tx, uuid.New())
	s := NewConversationStore(tx)
	otherDomain := int(itDomainID) - 1

	a, err := s.Open(ctx, &model.Conversation{ThreadID: th.id, DomainID: int(itDomainID)})
	require.NoError(t, err)

	_, err = s.Get(ctx, a.ID, otherDomain)
	require.ErrorIs(t, err, store.ErrConversationNotFound)

	_, err = s.FindOpen(ctx, th.id, otherDomain)
	require.ErrorIs(t, err, store.ErrConversationNotFound)

	_, err = s.Close(ctx, a.ID, otherDomain, model.ConversationCloseReasonFlowEnd)
	require.ErrorIs(t, err, store.ErrConversationNotFound, "another domain cannot close it")
}

func TestConversationColumns_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	ctx := t.Context()
	client := uuid.New()
	th := newITThread(t, tx, client)
	msgID, _ := th.message(t, model.MessageTypeText, client, nil)

	a, err := NewConversationStore(tx).Open(ctx, &model.Conversation{ThreadID: th.id, DomainID: int(itDomainID)})
	require.NoError(t, err)

	_, err = tx.Exec(ctx, `update im_message.messages set conversation_id = $1 where id = $2`, a.ID, msgID)
	require.NoError(t, err)

	var viewConversation *uuid.UUID
	require.NoError(t, tx.QueryRow(ctx,
		`select conversation_id from im_thread.v_messages where id = $1`, msgID).Scan(&viewConversation))
	assert.Equal(t, &a.ID, viewConversation, "history exposes the message's conversation")

	_, err = tx.Exec(ctx, `insert into im_thread.thread_variables (thread_id, variables, conversation_id) values ($1, '{}'::jsonb, $2)`, th.id, a.ID)
	require.NoError(t, err, "variables carry a conversation")
}
