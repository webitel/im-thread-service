package service

import (
	"context"
	"strings"

	"github.com/google/uuid"

	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/service/dto"
	"github.com/webitel/im-thread-service/internal/store"
)

const commandPrefix = "/"

type Command interface {
	Name() model.Command
	CanExecute(req CommandRequest) bool
	// Execute runs in the transaction that then saves the system message it
	// returns, so the command's effects and its message commit together.
	Execute(ctx context.Context, uow store.UnitOfWork, req CommandRequest) (*CommandResult, error)
}

// CommandResult is what a command leaves its caller to save and deliver.
type CommandResult struct {
	// Message is the command's system message, saved in Conversation.
	Message      *model.Message
	Conversation *givenConversation
	// Notices are system messages the command saved itself; external
	// providers get them after the commit.
	Notices []*model.Message
}

type BotController interface {
	// ReleaseBotControl stops the active bot in the caller's transaction.
	ReleaseBotControl(ctx context.Context, uow store.UnitOfWork, req *dto.ReleaseBotControlRequest) error
}

type AgentRemover interface {
	// RemoveAgents removes every agent from the thread in the caller's
	// transaction and returns their leave messages.
	RemoveAgents(ctx context.Context, uow store.UnitOfWork, req *dto.RemoveAgentsRequest) ([]*model.Message, error)
}

type CommandRequest struct {
	Thread  *model.Thread
	Message *dto.SendTextRequest
	Sender  *model.ThreadDialog
}

func newCommandRequest(thread *model.Thread, in *dto.SendTextRequest) CommandRequest {
	req := CommandRequest{Thread: thread, Message: in}
	if thread != nil {
		req.Sender = memberByContactID(thread.Members, in.From.ID)
	}

	return req
}

func memberByContactID(members []*model.ThreadDialog, contactID uuid.UUID) *model.ThreadDialog {
	for _, m := range members {
		if m != nil && m.ContactID == contactID {
			return m
		}
	}

	return nil
}

func memberByID(members []*model.ThreadDialog, id uuid.UUID) *model.ThreadDialog {
	for _, m := range members {
		if m != nil && m.ID == id {
			return m
		}
	}

	return nil
}

type CommandDispatcher struct {
	commands map[model.Command]Command
}

func NewCommandDispatcher(commands []Command) *CommandDispatcher {
	registry := make(map[model.Command]Command, len(commands))
	for _, cmd := range commands {
		registry[cmd.Name()] = cmd
	}

	return &CommandDispatcher{commands: registry}
}

// Match returns the command a text runs and its request; false when the text
// is no command or its sender cannot run it here, so it is sent as text.
func (d *CommandDispatcher) Match(thread *model.Thread, in *dto.SendTextRequest) (Command, CommandRequest, bool) {
	if in == nil {
		return nil, CommandRequest{}, false
	}

	cmd, ok := d.lookup(in.Body)
	if !ok {
		return nil, CommandRequest{}, false
	}

	req := newCommandRequest(thread, in)
	if !cmd.CanExecute(req) {
		return nil, CommandRequest{}, false
	}

	return cmd, req, true
}

func (d *CommandDispatcher) lookup(body string) (Command, bool) {
	body = strings.TrimSpace(body)
	if !strings.HasPrefix(body, commandPrefix) {
		return nil, false
	}

	cmd, ok := d.commands[model.Command(body)]

	return cmd, ok
}
