package service

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/store"
)

// The fake must behave like the postgres store where service tests rely on it
// (see conversation_store_integration_test.go).
func TestFakeConversationStore_Invariants(t *testing.T) {
	ctx := t.Context()
	s := newFakeConversationStore()
	threadID := uuid.New()

	const domainID, otherDomain = 1, 2

	_, err := s.FindOpen(ctx, threadID, domainID)
	require.ErrorIs(t, err, store.ErrConversationNotFound)

	a, err := s.Open(ctx, &model.Conversation{ThreadID: threadID, DomainID: domainID})
	require.NoError(t, err)
	require.NotEqual(t, uuid.Nil, a.ID)

	_, err = s.Open(ctx, &model.Conversation{ThreadID: threadID, DomainID: domainID})
	require.Error(t, err, "one open conversation per thread")

	_, err = s.Get(ctx, a.ID, otherDomain)
	require.ErrorIs(t, err, store.ErrConversationNotFound)

	_, err = s.Close(ctx, a.ID, otherDomain, model.ConversationCloseReasonFlowEnd)
	require.ErrorIs(t, err, store.ErrConversationNotFound, "another domain cannot close it")

	closed, err := s.Close(ctx, a.ID, domainID, model.ConversationCloseReasonFlowEnd)
	require.NoError(t, err)
	require.NotNil(t, closed)
	assert.Equal(t, model.ConversationCloseReasonFlowEnd, *closed.CloseReason)

	_, err = s.Close(ctx, a.ID, domainID, model.ConversationCloseReasonClientLeave)
	require.ErrorIs(t, err, store.ErrConversationNotFound, "closing twice is a no-op")

	b, err := s.Open(ctx, &model.Conversation{ThreadID: threadID, DomainID: domainID})
	require.NoError(t, err)

	open, err := s.FindOpen(ctx, threadID, domainID)
	require.NoError(t, err)
	assert.Equal(t, b.ID, open.ID)
}
