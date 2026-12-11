package service

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/service/dto"
)

func seedConversations(t *testing.T, convs *fakeConversationStore, threadID uuid.UUID, domainID, n int) []uuid.UUID {
	t.Helper()

	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	ids := make([]uuid.UUID, 0, n)

	for i := range n {
		id := uuid.New()
		at := base.Add(time.Duration(i) * time.Hour)
		convs.conv[id] = &model.Conversation{ID: id, DomainID: domainID, ThreadID: threadID, CreatedAt: at}
		ids = append(ids, id)
	}

	return ids
}

func conversationIDs(convs []*model.Conversation) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(convs))
	for _, c := range convs {
		out = append(out, c.ID)
	}

	return out
}

func TestConversationList_Pages(t *testing.T) {
	t.Parallel()

	const domainID = 1

	threadID := uuid.New()
	callerID := uuid.New()

	tests := []struct {
		name     string
		seeded   int
		page     int
		size     int
		wantIdx  []int
		wantNext bool
	}{
		{name: "default size returns newest twenty", seeded: 25, wantIdx: descending(24, 5), wantNext: true},
		{name: "second page", seeded: 5, page: 2, size: 2, wantIdx: []int{2, 1}, wantNext: true},
		{name: "last page has no next", seeded: 5, page: 3, size: 2, wantIdx: []int{0}},
		{name: "exact fit has no next", seeded: 3, size: 3, wantIdx: []int{2, 1, 0}},
		{name: "page past the end is empty", seeded: 2, page: 5, size: 2},
		{name: "size above the cap is clamped", seeded: 101, size: 500, wantIdx: descending(100, 1), wantNext: true},
		{name: "thread without conversations", seeded: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			convs := newFakeConversationStore()
			ids := seedConversations(t, convs, threadID, domainID, tt.seeded)
			seedConversations(t, convs, uuid.New(), domainID, 3)

			svc := NewConversation(fakeUnitOfWork{
				conversationStore:  convs,
				threadPreviewStore: &fakeThreadPreviewStore{canRead: true},
			}, slog.Default())

			got, next, err := svc.List(context.Background(), &dto.ListConversationsInput{
				ThreadID: threadID,
				DomainID: domainID,
				CallerID: callerID,
				Page:     tt.page,
				Size:     tt.size,
			})
			require.NoError(t, err)

			want := make([]uuid.UUID, 0, len(tt.wantIdx))
			for _, i := range tt.wantIdx {
				want = append(want, ids[i])
			}

			require.Equal(t, want, conversationIDs(got))
			require.Equal(t, tt.wantNext, next)
		})
	}
}

func descending(from, to int) []int {
	out := make([]int, 0, from-to+1)
	for i := from; i >= to; i-- {
		out = append(out, i)
	}

	return out
}

func TestConversationList_Access(t *testing.T) {
	t.Parallel()

	threadID := uuid.New()

	tests := []struct {
		name     string
		in       *dto.ListConversationsInput
		canRead  bool
		wantCode codes.Code
		wantLen  int
	}{
		{name: "nil request", wantCode: codes.InvalidArgument},
		{name: "no thread", in: &dto.ListConversationsInput{CallerID: uuid.New(), DomainID: 1}, wantCode: codes.InvalidArgument},
		{name: "no caller", in: &dto.ListConversationsInput{ThreadID: threadID, DomainID: 1}, wantCode: codes.InvalidArgument},
		{name: "system call without domain", in: &dto.ListConversationsInput{ThreadID: threadID, SystemCall: true}, wantCode: codes.InvalidArgument},
		{name: "caller cannot read the thread", in: &dto.ListConversationsInput{ThreadID: threadID, DomainID: 1, CallerID: uuid.New()}, wantCode: codes.PermissionDenied},
		{name: "caller can read the thread", in: &dto.ListConversationsInput{ThreadID: threadID, DomainID: 1, CallerID: uuid.New()}, canRead: true, wantLen: 2},
		{name: "system call skips the membership check", in: &dto.ListConversationsInput{ThreadID: threadID, DomainID: 1, SystemCall: true}, wantLen: 2},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			convs := newFakeConversationStore()
			seedConversations(t, convs, threadID, 1, 2)

			svc := NewConversation(fakeUnitOfWork{
				conversationStore:  convs,
				threadPreviewStore: &fakeThreadPreviewStore{canRead: tt.canRead},
			}, slog.Default())

			got, _, err := svc.List(context.Background(), tt.in)
			if tt.wantCode != codes.OK {
				require.Error(t, err)
				require.Equal(t, tt.wantCode, errors.Code(err))

				return
			}

			require.NoError(t, err)
			require.Len(t, got, tt.wantLen)
		})
	}
}
