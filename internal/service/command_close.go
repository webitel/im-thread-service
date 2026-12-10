package service

import (
	"context"
	"log/slog"
	"slices"

	"github.com/google/uuid"

	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/service/dto"
	"github.com/webitel/im-thread-service/internal/store"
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

// Execute stops the active bot under the thread lock. In a thread with
// conversations the /close of the customer or of an agent ends everything, as
// in chats before conversations: it stops every bot, removes the agents and
// closes the open conversation, which bot_stopped is then saved in.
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

	reason, ends := closeReason(thread)

	// Ending the conversation stops every bot, so none takes the thread over.
	if err = c.bots.ReleaseBotControl(ctx, uow, &dto.ReleaseBotControlRequest{
		ThreadID:          t.ID,
		InitiatorMemberID: initiatorMemberID,
		DomainID:          domainID,
		All:               ends,
	}); err != nil {
		return nil, err
	}

	log.InfoContext(ctx, "bot control released via /close")

	result := &CommandResult{
		Message:      buildBotStoppedMessage(in, t),
		Conversation: &givenConversation{id: thread.ConversationID},
	}

	if !ends {
		return result, nil
	}

	if result.Notices, err = c.agents.RemoveAgents(ctx, uow, &dto.RemoveAgentsRequest{
		ThreadID:           t.ID,
		DomainID:           domainID,
		InitiatorContactID: in.From.ID,
		Reason:             string(reason),
	}); err != nil {
		return nil, err
	}

	// The agents are gone, so bot_stopped is not addressed to them.
	result.Message.To = slices.DeleteFunc(result.Message.To, func(m *model.ThreadDialog) bool {
		return model.IsAgent(m.IsBot, m.ThreadRole)
	})

	if thread.ConversationID != nil {
		if err = closeConversation(ctx, uow, *thread.ConversationID, domainID, reason); err != nil {
			return nil, err
		}
	}

	log.InfoContext(ctx, "conversation ended via /close", slog.String("reason", string(reason)), slog.Int("agents_removed", len(result.Notices)))

	return result, nil
}

// closeReason is why the /close of the locked thread's sender ends its
// conversation: client_leave for the customer, agent_leave for an agent. false
// when it only stops the bot: a thread without conversations, or another
// sender.
func closeReason(thread *model.ConversationThread) (model.ConversationCloseReason, bool) {
	switch {
	case !thread.HasConversations():
		return "", false
	case thread.SenderIsCustomer():
		return model.ConversationCloseReasonClientLeave, true
	case thread.SenderIsAgent():
		return model.ConversationCloseReasonAgentLeave, true
	default:
		return "", false
	}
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
