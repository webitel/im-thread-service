package service

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/store"
)

// The fake must keep the invariants service tests rely on, the same ones the
// postgres store enforces (see conversation_store_integration_test.go).
func TestFakeConversationStore_Invariants(t *testing.T) {
	ctx := context.Background()
	s := newFakeConversationStore()
	threadID := uuid.New()

	const domainID, otherDomain = 1, 2

	_, err := s.FindOpen(ctx, threadID, domainID)
	require.ErrorIs(t, err, store.ErrConversationNotFound)

	_, err = s.FindLatest(ctx, threadID, domainID)
	require.ErrorIs(t, err, store.ErrConversationNotFound)

	for name, conv := range map[string]*model.Conversation{
		"nil":              nil,
		"no thread":        {DomainID: domainID, FirstMessageID: uuid.New()},
		"no first message": {ThreadID: threadID, DomainID: domainID},
		"no domain":        {ThreadID: threadID, FirstMessageID: uuid.New()},
	} {
		_, err = s.Open(ctx, conv)
		assert.Equal(t, codes.InvalidArgument, errors.Code(err), name)
	}

	a, err := s.Open(ctx, &model.Conversation{ThreadID: threadID, DomainID: domainID, FirstMessageID: uuid.New()})
	require.NoError(t, err)
	require.NotEqual(t, uuid.Nil, a.ID)

	_, err = s.Open(ctx, &model.Conversation{ID: a.ID, ThreadID: uuid.New(), DomainID: domainID, FirstMessageID: uuid.New()})
	assert.Equal(t, codes.AlreadyExists, errors.Code(err), "a caller-chosen id is unique")

	_, err = s.Open(ctx, &model.Conversation{ThreadID: threadID, DomainID: domainID, FirstMessageID: uuid.New()})
	require.ErrorIs(t, err, store.ErrConversationAlreadyOpen)

	_, err = s.Get(ctx, a.ID, otherDomain)
	require.ErrorIs(t, err, store.ErrConversationNotFound)

	closed, err := s.Close(ctx, a.ID, otherDomain, model.ConversationCloseFlowEnd)
	require.NoError(t, err)
	assert.False(t, closed, "another domain cannot close it")

	closed, err = s.Close(ctx, a.ID, domainID, model.ConversationCloseReason("timeout"))
	assert.Equal(t, codes.InvalidArgument, errors.Code(err))
	assert.False(t, closed, "an unknown reason closes nothing")

	closed, err = s.Close(ctx, a.ID, domainID, model.ConversationCloseFlowEnd)
	require.NoError(t, err)
	assert.True(t, closed)

	closed, err = s.Close(ctx, a.ID, domainID, model.ConversationCloseClientLeave)
	require.NoError(t, err)
	assert.False(t, closed, "closing twice is a no-op")

	got, err := s.Get(ctx, a.ID, domainID)
	require.NoError(t, err)
	assert.Equal(t, model.ConversationCloseFlowEnd, *got.CloseReason)

	b, err := s.Open(ctx, &model.Conversation{ThreadID: threadID, DomainID: domainID, FirstMessageID: uuid.New()})
	require.NoError(t, err)

	latest, err := s.FindLatest(ctx, threadID, domainID)
	require.NoError(t, err)
	assert.Equal(t, b.ID, latest.ID)
}
