package service

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/service/dto"
	queryobject "github.com/webitel/im-thread-service/internal/store/query_object"
)

// mergedHistoryStore returns fixed messages and keeps the SQL it was asked for.
type mergedHistoryStore struct {
	sql      string
	messages []*model.Message
}

func (f *mergedHistoryStore) Search(_ context.Context, query queryobject.QueryObject) ([]*model.Message, error) {
	sql, _, err := query.ToSQL()
	f.sql = sql

	return f.messages, err
}

func TestMessageHistoryService_MergedThreads(t *testing.T) {
	t.Parallel()

	survivor, absorbed := uuid.New(), uuid.New()

	newStore := func() *mergedHistoryStore {
		return &mergedHistoryStore{messages: []*model.Message{
			{ID: uuid.New(), ThreadID: survivor},
			{ID: uuid.New(), ThreadID: absorbed},
		}}
	}

	assertMarked := func(t *testing.T, store *mergedHistoryStore, messages model.MessageSlice) {
		t.Helper()

		assert.Contains(t, store.sql, queryobject.ThreadMergeTable, "the thread filter follows merges")
		require.Len(t, messages, 2)
		assert.Nil(t, messages[0].OriginThreadID, "a message of the requested thread has no origin")
		require.NotNil(t, messages[1].OriginThreadID)
		assert.Equal(t, absorbed, *messages[1].OriginThreadID)
		assert.Equal(t, survivor, messages[1].ThreadID, "an absorbed message is returned under the requested thread")
	}

	t.Run("search", func(t *testing.T) {
		t.Parallel()

		store := newStore()
		svc := &MessageHistoryService{messageHistoryStore: store}

		messages, _, err := svc.Search(context.Background(), &dto.HistoryMessageInputDTO{
			DomainID: 1, ThreadIDs: uuid.UUIDs{survivor}, CallerID: uuid.New(), Fields: []string{"id", "body"},
		})
		require.NoError(t, err)
		assertMarked(t, store, messages)
		assert.True(t, strings.Contains(store.sql, "thread_id"), "thread_id is read to tell absorbed messages")
	})

	t.Run("search messages", func(t *testing.T) {
		t.Parallel()

		store := newStore()
		svc := &MessageHistoryService{messageHistoryStore: store}

		messages, _, err := svc.SearchMessages(context.Background(), &dto.SearchMessagesInputDTO{
			DomainID: 1, ThreadIDs: uuid.UUIDs{survivor}, CallerID: uuid.New(), Term: "hello",
		})
		require.NoError(t, err)
		assertMarked(t, store, messages)
	})
}

func TestWithThreadIDField(t *testing.T) {
	t.Parallel()

	thread := uuid.UUIDs{uuid.New()}

	assert.Nil(t, withThreadIDField(nil, thread), "default fields already hold thread_id")
	assert.Equal(t, []string{"id"}, withThreadIDField([]string{"id"}, nil))
	assert.Equal(t, []string{"id", "thread_id"}, withThreadIDField([]string{"id"}, thread))
	assert.Equal(t, []string{"thread_id"}, withThreadIDField([]string{"thread_id"}, thread))
}
