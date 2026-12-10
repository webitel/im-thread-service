package service

import (
	"context"

	"github.com/google/uuid"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/event"
	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/store"
	queryobject "github.com/webitel/im-thread-service/internal/store/query_object"
)

// closeConversation leaves a closed conversation as it is; the caller holds the thread lock.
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

// endOwnerFlow closes the open conversation, or marks it while someone still holds it;
// only, when set, skips a different open one. The caller holds the thread lock.
func endOwnerFlow(ctx context.Context, uow store.UnitOfWork, thread *model.Thread, only *uuid.UUID, reason model.ConversationCloseReason) error {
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
	if err != nil {
		return err
	}

	if held {
		return uow.Conversations().MarkFlowEnded(ctx, conv.ID, conv.DomainID)
	}

	return closeConversation(ctx, uow, conv.ID, conv.DomainID, reason)
}

// closeAfterLeave runs after the leave message is stored: the owner bot leaving ends the
// owner flow, anyone else closes a flow-ended conversation nobody holds.
func closeAfterLeave(ctx context.Context, uow store.UnitOfWork, threadID uuid.UUID, domainID int, member uuid.UUID, isBot bool) error {
	conv, err := uow.Conversations().FindOpen(ctx, threadID, domainID)
	if errors.Is(err, store.ErrConversationNotFound) {
		return nil
	}

	if err != nil {
		return err
	}

	// Only a bot may be the owner bot; others matter only after the flow ended.
	if !isBot && conv.FlowEndedAt == nil {
		return nil
	}

	thread, err := uow.ThreadStore().Get(ctx, queryobject.NewThreadQueryObject().WithIDFilter(threadID).WithDomainIDFilter(domainID))
	if err != nil {
		return err
	}

	if thread.OwnerBotID != nil && *thread.OwnerBotID == member {
		return endOwnerFlow(ctx, uow, thread, nil, model.ConversationCloseReasonFlowEnd)
	}

	return closeFlowEnded(ctx, uow, thread, conv)
}

// closeIfFlowEnded runs after a bot left the control stack.
func closeIfFlowEnded(ctx context.Context, uow store.UnitOfWork, threadID uuid.UUID, domainID int) error {
	conv, err := uow.Conversations().FindOpen(ctx, threadID, domainID)
	if errors.Is(err, store.ErrConversationNotFound) {
		return nil
	}

	if err != nil || conv.FlowEndedAt == nil {
		return err
	}

	thread, err := uow.ThreadStore().Get(ctx, queryobject.NewThreadQueryObject().WithIDFilter(threadID).WithDomainIDFilter(domainID))
	if err != nil {
		return err
	}

	return closeFlowEnded(ctx, uow, thread, conv)
}

// resumeOwnerFlow clears the mark once the owner bot controls the thread again; with a
// transient bot in control the owner flow is still over.
func resumeOwnerFlow(ctx context.Context, uow store.UnitOfWork, threadID uuid.UUID, domainID int) error {
	conv, err := uow.Conversations().FindOpen(ctx, threadID, domainID)
	if errors.Is(err, store.ErrConversationNotFound) {
		return nil
	}

	if err != nil || conv.FlowEndedAt == nil {
		return err
	}

	thread, err := uow.ThreadStore().Get(ctx, queryobject.NewThreadQueryObject().WithIDFilter(threadID).WithDomainIDFilter(domainID))
	if err != nil {
		return err
	}

	if thread.OwnerBotID == nil || thread.BotControllerID == nil || *thread.BotControllerID != *thread.OwnerBotID {
		return nil
	}

	return uow.Conversations().ClearFlowEnded(ctx, threadID, domainID)
}

// closeFlowEnded expects thread read after the caller's changes.
func closeFlowEnded(ctx context.Context, uow store.UnitOfWork, thread *model.Thread, conv *model.Conversation) error {
	if conv.FlowEndedAt == nil {
		return nil
	}

	held, err := conversationHeld(ctx, uow, thread, conv)
	if err != nil || held {
		return err
	}

	return closeConversation(ctx, uow, conv.ID, conv.DomainID, model.ConversationCloseReasonAgentLeave)
}

// conversationHeld: a non-owner bot still in the thread is on the stack, or no bot
// controls and an agent who joined during the conversation is present.
func conversationHeld(ctx context.Context, uow store.UnitOfWork, thread *model.Thread, conv *model.Conversation) (bool, error) {
	members, err := uow.ThreadDialogStore().GetQuickView(ctx, &model.ThreadDialogStoreFilter{
		ThreadIDs: []uuid.UUID{conv.ThreadID},
	})
	if err != nil {
		return false, err
	}

	stack, err := uow.BotControl().GetStack(ctx, conv.ThreadID)
	if err != nil {
		return false, err
	}

	// A bot removed from the thread may keep its stack entry; it works no more.
	for _, entry := range stack {
		if entry.MemberID != nil && (thread.OwnerBotID == nil || *entry.MemberID != *thread.OwnerBotID) &&
			memberByID(members, *entry.MemberID) != nil {
			return true, nil
		}
	}

	if thread.BotControllerID != nil {
		return false, nil
	}

	for _, m := range members {
		if m != nil && model.IsAgent(m.IsBot, m.ThreadRole) && !m.CreatedAt.Before(conv.CreatedAt) {
			return true, nil
		}
	}

	return false, nil
}
