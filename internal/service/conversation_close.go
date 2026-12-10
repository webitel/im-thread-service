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

// endOwnerFlow ends the owner flow in the thread's open conversation: the
// conversation closes with reason once nobody but the owner bot works in it,
// and otherwise records that the flow ended, so the last one holding it
// closes it on leaving. only, when set, is the conversation the trigger
// belongs to: a different open one is left alone. The caller holds the
// thread lock.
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

// closeAfterLeave ends what member leaving the thread ends, once its leave
// message is stored. The owner bot leaving ends the owner flow; anyone else
// leaving closes the open conversation with agent_leave when its owner flow
// had ended and nobody holds it any more. The caller holds the thread lock.
func closeAfterLeave(ctx context.Context, uow store.UnitOfWork, threadID uuid.UUID, domainID int, member uuid.UUID, isBot bool) error {
	conv, err := uow.Conversations().FindOpen(ctx, threadID, domainID)
	if errors.Is(err, store.ErrConversationNotFound) {
		return nil
	}

	if err != nil {
		return err
	}

	// Only a bot may be the owner bot; anyone else matters only after the
	// owner flow ended.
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

// closeIfFlowEnded closes the thread's open conversation with agent_leave
// when its owner flow had ended and nobody holds it any more, after a bot
// left the control stack. The caller holds the thread lock.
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

// resumeOwnerFlow clears the flow-ended mark of the thread's open conversation
// once the owner bot controls the thread again: an owner flow may run in it,
// so the flow's end closes it and an agent leaving does not. With a transient
// bot in control the mark stays: the owner flow is still over, and that bot's
// completion closes the conversation. The caller holds the thread lock and
// has restored bot control.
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

// closeFlowEnded closes conv with agent_leave when its owner flow had ended
// and nobody holds it; thread is read after the caller's changes.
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

// conversationHeld reports whether someone besides the owner bot works in
// conv: another bot still in the thread on the control stack, or an agent who joined during it
// and leads the chat, which no bot controls then. An agent who handed the
// thread back to the bot only waits to be removed.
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
