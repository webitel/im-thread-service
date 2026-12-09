package service

import (
	"context"

	"github.com/google/uuid"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/event"
	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/store"
)

// closeConversation closes conversation id with reason and publishes
// conversation.closed; one that is already closed is left as it is. The caller
// holds the thread lock.
func closeConversation(ctx context.Context, uow store.UnitOfWork, id uuid.UUID, domainID int, reason model.ConversationCloseReason) error {
	conv, err := uow.Conversations().Close(ctx, id, domainID, reason)
	if errors.Is(err, store.ErrConversationNotFound) {
		return nil
	}

	if err != nil {
		return err
	}

	closed := &event.ConversationClosed{
		ConversationID: conv.ID,
		ThreadID:       conv.ThreadID,
		DomainID:       int32(conv.DomainID), //nolint:gosec // G115: domain ids reach the service as int32 proto fields
		Reason:         string(reason),
		OccurredAt:     *conv.ClosedAt,
	}

	return uow.Outbox().Publish(ctx, closed.Topic(), closed)
}

// closeUnheldConversation closes the open conversation of thread with reason
// once nobody but the owner bot works in it. only, when set, is the
// conversation the trigger belongs to: a different open one is left alone.
// The caller holds the thread lock.
func closeUnheldConversation(ctx context.Context, uow store.UnitOfWork, thread *model.Thread, only *uuid.UUID, reason model.ConversationCloseReason) error {
	conv, err := uow.Conversations().FindOpen(ctx, thread.ID, thread.DomainID)
	if errors.Is(err, store.ErrConversationNotFound) {
		return nil
	}

	if err != nil {
		return err
	}

	if only != nil && *only != conv.ID {
		return nil
	}

	held, err := conversationHeld(ctx, uow, thread, conv)
	if err != nil || held {
		return err
	}

	return closeConversation(ctx, uow, conv.ID, conv.DomainID, reason)
}

// conversationHeld reports whether someone besides the owner bot works in
// conv: another bot on the control stack, or an agent who joined during it
// and leads the chat, which no bot controls then. An agent who handed the
// thread back to the bot only waits to be removed.
func conversationHeld(ctx context.Context, uow store.UnitOfWork, thread *model.Thread, conv *model.Conversation) (bool, error) {
	stack, err := uow.BotControl().GetStack(ctx, conv.ThreadID)
	if err != nil {
		return false, err
	}

	for _, entry := range stack {
		if entry.MemberID != nil && (thread.OwnerBotID == nil || *entry.MemberID != *thread.OwnerBotID) {
			return true, nil
		}
	}

	if thread.BotControllerID != nil {
		return false, nil
	}

	members, err := uow.ThreadDialogStore().GetQuickView(ctx, &model.ThreadDialogStoreFilter{
		ThreadIDs: []uuid.UUID{conv.ThreadID},
	})
	if err != nil {
		return false, err
	}

	for _, m := range members {
		if m != nil && model.IsAgent(m.IsBot, m.ThreadRole) && !m.CreatedAt.Before(conv.CreatedAt) {
			return true, nil
		}
	}

	return false, nil
}
