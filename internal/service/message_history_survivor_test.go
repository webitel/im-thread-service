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
)

type historyRead func(svc *MessageHistoryService, threadIDs uuid.UUIDs, fields []string) (model.MessageSlice, error)

func historyReads() map[string]historyRead {
	return map[string]historyRead{
		"search messages": func(svc *MessageHistoryService, threadIDs uuid.UUIDs, fields []string) (model.MessageSlice, error) {
			messages, _, err := svc.SearchMessages(context.Background(), &dto.SearchMessagesInputDTO{
				DomainID: 1, ThreadIDs: threadIDs, CallerID: uuid.New(), Term: "hello", Fields: fields,
			})

			return messages, err
		},
		"history": func(svc *MessageHistoryService, threadIDs uuid.UUIDs, fields []string) (model.MessageSlice, error) {
			messages, _, err := svc.Search(context.Background(), &dto.HistoryMessageInputDTO{
				DomainID: 1, ThreadIDs: threadIDs, CallerID: uuid.New(), Fields: fields,
			})

			return messages, err
		},
	}
}

type wantThread struct {
	thread uuid.UUID
	origin uuid.UUID // uuid.Nil: no origin_thread_id
}

func TestMessageHistoryService_SurvivorThread(t *testing.T) {
	t.Parallel()

	// first absorbed into middle, middle into survivor.
	survivor, middle, first, unrelated := uuid.New(), uuid.New(), uuid.New(), uuid.New()

	tests := []struct {
		name         string
		requested    uuid.UUIDs
		stored       []model.Message
		want         []wantThread
		readSurvivor bool
	}{
		{
			name:      "requested thread replaces the absorbed ones of a chain",
			requested: uuid.UUIDs{survivor},
			stored:    []model.Message{{ThreadID: survivor}, {ThreadID: middle}, {ThreadID: first}},
			want:      []wantThread{{thread: survivor}, {thread: survivor, origin: middle}, {thread: survivor, origin: first}},
		},
		{
			name:      "a requested thread that was absorbed itself is kept",
			requested: uuid.UUIDs{middle},
			stored:    []model.Message{{ThreadID: middle}, {ThreadID: first}},
			want:      []wantThread{{thread: middle}, {thread: middle, origin: first}},
		},
		{
			name: "without a thread filter the final survivor is returned",
			stored: []model.Message{
				{ThreadID: first, SurvivorThreadID: &survivor},
				{ThreadID: unrelated},
				{ThreadID: middle, SurvivorThreadID: &survivor},
				{ThreadID: survivor},
			},
			want: []wantThread{
				{thread: survivor, origin: first},
				{thread: unrelated},
				{thread: survivor, origin: middle},
				{thread: survivor},
			},
			readSurvivor: true,
		},
	}

	for method, read := range historyReads() {
		for _, tt := range tests {
			t.Run(method+"/"+tt.name, func(t *testing.T) {
				t.Parallel()

				messageStore := &mergedHistoryStore{}

				for _, stored := range tt.stored {
					message := stored
					message.ID = uuid.New()
					messageStore.messages = append(messageStore.messages, &message)
				}

				svc := &MessageHistoryService{messageHistoryStore: messageStore}

				messages, err := read(svc, tt.requested, nil)
				require.NoError(t, err)

				got := []wantThread{}

				for _, m := range messages {
					item := wantThread{thread: m.ThreadID}
					if m.OriginThreadID != nil {
						item.origin = *m.OriginThreadID
					}

					got = append(got, item)
				}

				assert.Equal(t, tt.want, got)
				assert.Equal(t, tt.readSurvivor, strings.Contains(messageStore.sql, "as survivor_thread_id"),
					"survivor_thread_id is read only without a thread filter")
			})
		}
	}
}
