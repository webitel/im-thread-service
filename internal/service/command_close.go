package service

import (
	"context"
	"log/slog"
	"slices"

	"github.com/google/uuid"

	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/service/dto"
	"github.com/webitel/im-thread-service/internal/store"
	queryobject "github.com/webitel/im-thread-service/internal/store/query_object"
)

const botStoppedSystemType = "bot_stopped"

type CloseCommand struct {
	bots   BotController
	agents AgentRemover
	logger *slog.Logger
}

var _ Command = (*CloseCommand)(nil)

func NewCloseCommand(bots BotController, agents AgentRemover, logger *slog.Logger) *CloseCommand {
	return &CloseCommand{bots: bots, agents: agents, logger: logger}
}

func (c *CloseCommand) Name() model.Command {
	return model.CommandClose
}

// CanExecute allows /close from anyone but a bot while a bot controls the
// thread, and from the customer of a thread a bot founded at any time.
func (c *CloseCommand) CanExecute(req CommandRequest) bool {
	if req.Thread == nil || (req.Sender != nil && req.Sender.IsBot) {
		return false
	}

	if req.Thread.BotControllerID != nil {
		return req.Sender == nil || req.Sender.ID != *req.Thread.BotControllerID
	}

	return isCustomer(req.Thread, req.Sender)
}

// isCustomer reports whether sender is the person who founded the thread
// together with its owner bot, as ConversationThread.HasConversations and
// SenderIsCustomer, but only while the owner bot is still in the thread: the
// members read before the lock do not include one that left.
func isCustomer(thread *model.Thread, sender *model.ThreadDialog) bool {
	if thread.OwnerBotID == nil || sender == nil || sender.IsBot || sender.ThreadRole != model.RoleOwner || sender.InvitedBy != nil {
		return false
	}

	ownerBot := memberByID(thread.Members, *thread.OwnerBotID)

	return ownerBot != nil && ownerBot.ThreadRole == model.RoleOwner
}

// Execute stops the active bot under the thread lock. The customer's /close
// also removes the agents and closes the open conversation, which bot_stopped
// is then saved in; anyone else's /close that stops the owner bot leaves the
// conversation to its agents.
func (c *CloseCommand) Execute(ctx context.Context, uow store.UnitOfWork, req CommandRequest) (*CommandResult, error) {
	in, t := req.Message, req.Thread
	domainID := int(in.DomainID)

	log := c.logger.With("operation", "command.close", slog.String("thread_id", t.ID.String()))

	// The initiator is From, not send_as, as in CanExecute.
	thread, err := uow.Conversations().LockThread(ctx, t.ID, domainID, in.From.ID)
	if err != nil {
		return nil, err
	}

	var initiatorMemberID uuid.UUID
	if req.Sender != nil {
		initiatorMemberID = req.Sender.ID
	}

	customer := thread.HasConversations() && thread.SenderIsCustomer()

	// The customer's /close stops every bot, so none takes the thread over.
	if err = c.bots.ReleaseBotControl(ctx, uow, &dto.ReleaseBotControlRequest{
		ThreadID:          t.ID,
		InitiatorMemberID: initiatorMemberID,
		DomainID:          domainID,
		All:               customer,
	}); err != nil {
		return nil, err
	}

	log.InfoContext(ctx, "bot control released via /close")

	result := &CommandResult{
		Message:      buildBotStoppedMessage(in, t),
		Conversation: &givenConversation{id: thread.ConversationID},
	}

	if !customer {
		return result, c.endStoppedOwnerFlow(ctx, uow, thread)
	}

	if result.Notices, err = c.agents.RemoveAgents(ctx, uow, &dto.RemoveAgentsRequest{
		ThreadID:           t.ID,
		DomainID:           domainID,
		InitiatorContactID: in.From.ID,
		Reason:             string(model.ConversationCloseReasonClientLeave),
	}); err != nil {
		return nil, err
	}

	// The agents are gone, so bot_stopped is not addressed to them.
	result.Message.To = slices.DeleteFunc(result.Message.To, func(m *model.ThreadDialog) bool {
		return model.IsAgent(m.IsBot, m.ThreadRole)
	})

	if thread.ConversationID != nil {
		if err = closeConversation(ctx, uow, *thread.ConversationID, domainID, model.ConversationCloseReasonClientLeave); err != nil {
			return nil, err
		}
	}

	log.InfoContext(ctx, "customer ended the conversation via /close", slog.Int("agents_removed", len(result.Notices)))

	return result, nil
}

// endStoppedOwnerFlow ends the owner flow in the open conversation when the
// /close of someone other than the customer left no bot in control: the
// conversation then lasts while an agent holds it and closes when the last
// one leaves. A transient bot stopped hands control back to the owner bot,
// and flow_manager starts its flow afresh: the conversation is the owner
// flow's again.
func (c *CloseCommand) endStoppedOwnerFlow(ctx context.Context, uow store.UnitOfWork, locked *model.ConversationThread) error {
	if locked.ConversationID == nil {
		return nil
	}

	thread, err := uow.ThreadStore().Get(ctx, queryobject.NewThreadQueryObject().WithIDFilter(locked.ThreadID).WithDomainIDFilter(locked.DomainID))
	if err != nil {
		return err
	}

	if thread.BotControllerID != nil {
		return resumeOwnerFlow(ctx, uow, locked.ThreadID, locked.DomainID)
	}

	return endOwnerFlow(ctx, uow, thread, locked.ConversationID, model.ConversationCloseReasonAgentLeave)
}

func buildBotStoppedMessage(in *dto.SendTextRequest, t *model.Thread) *model.Message {
	to := make([]*model.ThreadDialog, 0, len(t.Members))
	for _, m := range t.Members {
		if m != nil && !m.IsBot {
			to = append(to, m)
		}
	}

	msg := &model.Message{
		ThreadID:       t.ID,
		DomainID:       int32(in.DomainID),
		From:           in.From,
		SendTo:         in.To,
		SendAs:         in.SendAs,
		Body:           in.Body,
		To:             to,
		Type:           model.MessageTypeSystem,
		IdempotencyKey: in.SendID,
		Metadata:       model.BuildMetadata(in.Body, nil),
		System: &model.MessageSystem{
			Type:     botStoppedSystemType,
			Metadata: make(map[string]any),
		},
	}

	msg.SetMemberFromSlice(t.Members)

	return msg
}
