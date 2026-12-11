package service

import (
	"context"

	"github.com/google/uuid"

	"github.com/webitel/im-thread-service/internal/domain/event"
	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/store"
)

type saveMessageFunc func(context.Context, *model.Message) (*model.Message, error)

// givenConversation is a conversation already chosen for a message; a nil id means none.
type givenConversation struct {
	id *uuid.UUID
}

// saveInConversation saves msg under the thread lock; the caller's transaction must
// not hold a thread_dialog row lock unless it locked the thread first.
func saveInConversation(ctx context.Context, uow store.UnitOfWork, msg *model.Message, save saveMessageFunc, given *givenConversation) (*model.Message, error) {
	thread, err := uow.Conversations().LockThread(ctx, msg.ThreadID, int(msg.DomainID), msg.GetSender())
	if err != nil {
		return nil, err
	}

	switch {
	case given != nil:
		msg.ConversationID = given.id
	case opensConversation(thread, msg.Type):
		if msg.ConversationID, err = openConversation(ctx, uow, thread, msg.DomainID); err != nil {
			return nil, err
		}
	default:
		msg.ConversationID = thread.ConversationID
	}

	return save(ctx, msg)
}

// opensConversation: a customer's non-system message, while none is open.
func opensConversation(thread *model.ConversationThread, msgType model.MessageType) bool {
	return thread.ConversationID == nil && thread.HasConversations() &&
		thread.SenderIsCustomer() && msgType != model.MessageTypeSystem
}

func openConversation(ctx context.Context, uow store.UnitOfWork, thread *model.ConversationThread, domainID int32) (*uuid.UUID, error) {
	conv, err := uow.Conversations().Open(ctx, &model.Conversation{DomainID: thread.DomainID, ThreadID: thread.ThreadID})
	if err != nil {
		return nil, err
	}

	opened := &event.ConversationOpened{
		ConversationID: conv.ID,
		ThreadID:       conv.ThreadID,
		DomainID:       int64(domainID),
		OccurredAt:     conv.CreatedAt,
	}

	if err = uow.Outbox().Publish(ctx, opened.Topic(), opened); err != nil {
		return nil, err
	}

	return &conv.ID, nil
}
