package service

import (
	"context"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/service/dto"
	"github.com/webitel/im-thread-service/internal/store"
)

func newReadService(statuses store.MessageStatusStore, dialogs store.ThreadDialogStore, outbox *fakeOutboxStore) *MessageService {
	return &MessageService{logger: slog.Default(), uow: fakeUnitOfWork{
		messageStatusStore: statuses,
		threadDialogStore:  dialogs,
		outboxStore:        outbox,
	}}
}

func TestMessageServiceRead_AlreadyReadSucceedsWithoutEvent(t *testing.T) {
	threadID, contactID := uuid.New(), uuid.New()
	dialogs := &fakeThreadDialogStore{
		quickViewResult: []*model.ThreadDialog{{ThreadID: threadID, ContactID: contactID}},
	}
	outbox := &fakeOutboxStore{}

	err := newReadService(&recordingMessageStatusStore{}, dialogs, outbox).Read(context.Background(), &dto.ReadMessageRequest{
		ThreadID: threadID.String(), UserID: contactID.String(), DomainID: 7, UpToSeq: 5,
	})

	require.NoError(t, err)
	require.Empty(t, outbox.published)
	require.Equal(t, []uuid.UUID{threadID}, dialogs.lastFilter.ThreadIDs)
	require.Equal(t, []uuid.UUID{contactID}, dialogs.lastFilter.ContactIDs)
	require.Equal(t, 7, dialogs.lastFilter.DomainID)
	require.False(t, dialogs.lastFilter.IncludeDeleted)
}

func TestMessageServiceRead_NonMemberIsForbidden(t *testing.T) {
	outbox := &fakeOutboxStore{}

	err := newReadService(&recordingMessageStatusStore{}, &fakeThreadDialogStore{}, outbox).Read(context.Background(), &dto.ReadMessageRequest{
		ThreadID: uuid.NewString(), UserID: uuid.NewString(), DomainID: 7, UpToSeq: 5,
	})

	require.Equal(t, codes.PermissionDenied, errors.Code(err))
	require.Empty(t, outbox.published)
}

func TestMessageServiceRead_MovedHorizonPublishesStatus(t *testing.T) {
	threadID, contactID := uuid.New(), uuid.New()
	statuses := &recordingMessageStatusStore{changes: []*model.StatusChange{
		{ThreadID: threadID, MemberID: contactID, UpToSeq: 5, Status: model.MessageDeliveryStatusRead},
	}}
	dialogs := &fakeThreadDialogStore{
		quickViewResult: []*model.ThreadDialog{{ThreadID: threadID, ContactID: contactID}},
	}
	outbox := &fakeOutboxStore{}

	err := newReadService(statuses, dialogs, outbox).Read(context.Background(), &dto.ReadMessageRequest{
		ThreadID: threadID.String(), UserID: contactID.String(), DomainID: 7, UpToSeq: 5,
	})

	require.NoError(t, err)
	require.Len(t, outbox.published, 1)
}

// resolvingStatusStore stands in for MarkRead resolving a message id to its seq in place.
type resolvingStatusStore struct {
	recordingMessageStatusStore

	seq int64
}

func (r *resolvingStatusStore) MarkRead(_ context.Context, receipts []*model.ReadReceipt) ([]*model.StatusChange, error) {
	receipts[0].UpToSeq = r.seq

	return nil, nil
}

func TestMessageServiceRead_ByMessageID(t *testing.T) {
	threadID, contactID := uuid.New(), uuid.New()

	for _, tt := range []struct {
		name string
		seq  int64
		want codes.Code
	}{
		{name: "already read message", seq: 5, want: codes.OK},
		{name: "unknown message", seq: 0, want: codes.NotFound},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dialogs := &fakeThreadDialogStore{
				quickViewResult: []*model.ThreadDialog{{ThreadID: threadID, ContactID: contactID}},
			}

			err := newReadService(&resolvingStatusStore{seq: tt.seq}, dialogs, &fakeOutboxStore{}).Read(context.Background(), &dto.ReadMessageRequest{
				ThreadID: threadID.String(), UserID: contactID.String(), DomainID: 7, MessageID: uuid.NewString(),
			})

			require.Equal(t, tt.want, errors.Code(err))
		})
	}
}

type failingDialogStore struct {
	fakeThreadDialogStore
}

func (*failingDialogStore) GetQuickView(context.Context, *model.ThreadDialogStoreFilter) ([]*model.ThreadDialog, error) {
	return nil, errors.New("connection reset")
}

func TestMessageServiceRead_MembershipLookupFailureIsInternal(t *testing.T) {
	err := newReadService(&recordingMessageStatusStore{}, &failingDialogStore{}, &fakeOutboxStore{}).Read(context.Background(), &dto.ReadMessageRequest{
		ThreadID: uuid.NewString(), UserID: uuid.NewString(), DomainID: 7, UpToSeq: 5,
	})

	require.Equal(t, codes.Internal, errors.Code(err))
}
