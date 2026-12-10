package service

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/event"
	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/domain/shared"
	"github.com/webitel/im-thread-service/internal/service/dto"
	"github.com/webitel/im-thread-service/internal/store"
)

// fakeThreadManager records what /close stops and counts EnsureDirectThread calls.
type fakeThreadManager struct {
	ensureCalls        int
	releaseCalls       int
	lastReleaseRequest *dto.ReleaseBotControlRequest
	ensureResult       *model.Thread

	removeRequests []*dto.RemoveAgentsRequest
	// leaveMessages is what RemoveAgents returns.
	leaveMessages []*model.Message
}

func (f *fakeThreadManager) EnsureDirectThread(_ context.Context, _ *dto.EnsureDirectThreadRequest) (*model.Thread, error) {
	f.ensureCalls++

	return f.ensureResult, nil
}

func (f *fakeThreadManager) ReleaseBotControl(_ context.Context, _ store.UnitOfWork, req *dto.ReleaseBotControlRequest) error {
	f.releaseCalls++
	f.lastReleaseRequest = req

	return nil
}

func (f *fakeThreadManager) RemoveAgents(_ context.Context, _ store.UnitOfWork, req *dto.RemoveAgentsRequest) ([]*model.Message, error) {
	f.removeRequests = append(f.removeRequests, req)

	return f.leaveMessages, nil
}

var (
	_ ThreadManager = (*fakeThreadManager)(nil)
	_ BotController = (*fakeThreadManager)(nil)
	_ AgentRemover  = (*fakeThreadManager)(nil)
)

// sentRecorder records the messages handed to external providers.
type sentRecorder struct {
	fakeProvidersAdapter

	sent []*model.Message
}

func (r *sentRecorder) SendMessage(_ context.Context, msg *model.Message) error {
	r.sent = append(r.sent, msg)

	return nil
}

func senderRequest(from uuid.UUID) *dto.SendTextRequest {
	return &dto.SendTextRequest{From: shared.Peer{ID: from}}
}

func TestCloseCommand_CanExecute(t *testing.T) {
	botMemberID := uuid.New()
	userContactID := uuid.New()
	botContactID := uuid.New()
	agentContactID := uuid.New()

	threadWithBot := func() *model.Thread {
		return &model.Thread{
			ID:              uuid.New(),
			BotControllerID: &botMemberID,
			OwnerBotID:      &botMemberID,
			Members: []*model.ThreadDialog{
				{BaseModel: shared.BaseModel{ID: uuid.New()}, ContactID: userContactID, ThreadRole: model.RoleOwner},
				{BaseModel: shared.BaseModel{ID: botMemberID}, ContactID: botContactID, ThreadRole: model.RoleOwner, IsBot: true},
				{BaseModel: shared.BaseModel{ID: uuid.New()}, ContactID: agentContactID, ThreadRole: model.RoleMember},
			},
		}
	}

	cmd := NewCloseCommand(nil, nil, nil)

	t.Run("user stops active bot", func(t *testing.T) {
		require.True(t, cmd.CanExecute(newCommandRequest(threadWithBot(), senderRequest(userContactID))))
	})

	t.Run("sender is a bot", func(t *testing.T) {
		require.False(t, cmd.CanExecute(newCommandRequest(threadWithBot(), senderRequest(botContactID))))
	})

	t.Run("nil thread", func(t *testing.T) {
		require.False(t, cmd.CanExecute(newCommandRequest(nil, senderRequest(userContactID))))
	})

	t.Run("sender not a member still stops bot", func(t *testing.T) {
		// An external sender with no membership row may still issue /close.
		require.True(t, cmd.CanExecute(newCommandRequest(threadWithBot(), senderRequest(uuid.New()))))
	})

	t.Run("customer ends a thread no bot controls", func(t *testing.T) {
		thread := threadWithBot()
		thread.BotControllerID = nil
		require.True(t, cmd.CanExecute(newCommandRequest(thread, senderRequest(userContactID))))
	})

	t.Run("agent while no bot controls", func(t *testing.T) {
		thread := threadWithBot()
		thread.BotControllerID = nil
		require.False(t, cmd.CanExecute(newCommandRequest(thread, senderRequest(agentContactID))))
	})

	t.Run("owner someone invited while no bot controls", func(t *testing.T) {
		thread := threadWithBot()
		thread.BotControllerID = nil
		thread.Members[0].InvitedBy = &agentContactID
		require.False(t, cmd.CanExecute(newCommandRequest(thread, senderRequest(userContactID))))
	})

	t.Run("founder of a thread with no owner bot", func(t *testing.T) {
		thread := threadWithBot()
		thread.BotControllerID = nil
		thread.OwnerBotID = nil
		require.False(t, cmd.CanExecute(newCommandRequest(thread, senderRequest(userContactID))), "sent to the agent as text")
	})

	t.Run("founder of a thread no bot founded", func(t *testing.T) {
		thread := threadWithBot()
		thread.BotControllerID = nil
		thread.Members[1].ThreadRole = model.RoleMember
		require.False(t, cmd.CanExecute(newCommandRequest(thread, senderRequest(userContactID))))
	})
}

func TestCloseCommand_Execute_ReleasesBotAndPersistsConfirmation(t *testing.T) {
	threadID := uuid.New()
	userContactID := uuid.New()
	botContactID := uuid.New()
	botMemberID := uuid.New()
	userMemberID := uuid.New()

	thread := &model.Thread{
		ID:              threadID,
		BotControllerID: &botMemberID,
		Members: []*model.ThreadDialog{
			{BaseModel: shared.BaseModel{ID: userMemberID}, ContactID: userContactID, IsBot: false},
			{BaseModel: shared.BaseModel{ID: botMemberID}, ContactID: botContactID, IsBot: true},
		},
	}

	threader := &fakeThreadManager{}
	messageStore := &fakeMessageStore{}
	outboxStore := &fakeOutboxStore{}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	sender := &MessageService{
		tagHooks: &fakeTagHooks{},
		logger:   logger,
		uow: fakeUnitOfWork{
			messageStore: messageStore,
			outboxStore:  outboxStore,
		},
	}

	cmd := NewCloseCommand(threader, threader, logger)

	in := &dto.SendTextRequest{
		From:     shared.Peer{ID: userContactID},
		To:       shared.Peer{ID: botContactID},
		Body:     model.CommandClose.String(),
		DomainID: 1,
	}

	resp, err := sender.runCommand(t.Context(), in, cmd, newCommandRequest(thread, in))
	require.NoError(t, err)

	// Bot control is released for this thread on behalf of the initiating user member.
	require.Equal(t, 1, threader.releaseCalls)
	require.Equal(t, threadID, threader.lastReleaseRequest.ThreadID)
	require.Equal(t, userMemberID, threader.lastReleaseRequest.InitiatorMemberID)

	// The confirmation is saved directly, without re-resolving the thread — otherwise
	// EnsureDirectThread would re-arm and restart the bot we just released.
	require.Equal(t, 0, threader.ensureCalls, "must not re-run EnsureDirectThread")

	require.Empty(t, threader.removeRequests, "a thread without conversations keeps its members")

	saved := messageStore.lastSavedSystemMessage
	require.NotNil(t, saved, "bot_stopped confirmation must be persisted")
	require.Equal(t, threadID, saved.ThreadID)
	require.Equal(t, model.MessageTypeSystem, saved.Type)
	require.Equal(t, botStoppedSystemType, saved.System.Type)
	require.Equal(t, model.CommandClose.String(), saved.Body)
	// messages.metadata is JSONB NOT NULL; a nil map fails the insert and nothing shows in chat.
	require.NotNil(t, saved.Metadata, "messages.metadata is NOT NULL")

	// The confirmation must reach the user but never the bot (a bot recipient restarts the flow).
	require.NotEmpty(t, saved.To)

	for _, m := range saved.To {
		require.False(t, m.IsBot, "bot must not be a recipient of the bot_stopped confirmation")
	}

	require.Equal(t, saved.ID, resp.ID)
}

// failingCommand is a command whose Execute fails with err.
type failingCommand struct {
	err error
}

func (failingCommand) Name() model.Command { return model.CommandClose }

func (failingCommand) CanExecute(CommandRequest) bool { return true }

func (c failingCommand) Execute(context.Context, store.UnitOfWork, CommandRequest) (*CommandResult, error) {
	return nil, c.err
}

// A failed command saves and sends nothing; its caller gets a missing thread
// or a bad request as it is, and anything else as an internal error.
func TestRunCommand_Failure(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		err  error
		want codes.Code
	}{
		{name: "thread not found", err: errors.NotFound("thread not found"), want: codes.NotFound},
		{name: "bad request", err: errors.InvalidArgument("thread_id is required"), want: codes.InvalidArgument},
		{name: "anything else", err: errors.New("synthetic failure"), want: codes.Internal},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			messageStore := &fakeMessageStore{}
			outboxStore := &fakeOutboxStore{}
			providers := &sentRecorder{}

			sender := &MessageService{
				tagHooks:         &fakeTagHooks{},
				logger:           slog.New(slog.NewTextHandler(io.Discard, nil)),
				uow:              fakeUnitOfWork{messageStore: messageStore, outboxStore: outboxStore},
				providersAdapter: providers,
			}

			in := &dto.SendTextRequest{From: shared.Peer{ID: uuid.New()}, Body: model.CommandClose.String(), DomainID: 1}

			resp, err := sender.runCommand(t.Context(), in, failingCommand{err: tc.err}, newCommandRequest(&model.Thread{ID: uuid.New()}, in))
			require.Error(t, err)
			assert.Nil(t, resp)
			assert.Equal(t, tc.want, errors.Code(err))
			assert.Nil(t, messageStore.lastSavedSystemMessage)
			assert.Empty(t, outboxStore.published)
			assert.Empty(t, providers.sent)
		})
	}
}

// The customer's /close ends the conversation for everyone; anyone else only
// stops the bot.
func TestCloseCommand_Execute_ByWhoSendsIt(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		// sender picks who sends /close; ownerBotAddedLater makes the thread
		// one founded by people.
		sender             func(f *conversationFixture) uuid.UUID
		ownerBotAddedLater bool
		wantClosed         bool
	}{
		{name: "customer", sender: func(f *conversationFixture) uuid.UUID { return f.customer }, wantClosed: true},
		{name: "agent", sender: func(f *conversationFixture) uuid.UUID { return f.agent }},
		{name: "founder of a thread founded by people", sender: func(f *conversationFixture) uuid.UUID { return f.customer }, ownerBotAddedLater: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newConversationFixture(t)
			open := f.send(t, f.customer, model.MessageTypeText).ConversationID
			require.NotNil(t, open)

			if tc.ownerBotAddedLater {
				f.convs.ownerBotAddedLater(f.threadID)
			}

			leave := &model.Message{ID: uuid.New(), ThreadID: f.threadID}
			threader := &fakeThreadManager{leaveMessages: []*model.Message{leave}}
			messageStore := &fakeMessageStore{}
			providers := &sentRecorder{}
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))

			f.uow.messageStore = messageStore
			// A bot still controls the thread after the release: the owner bot
			// took over from a stopped transient one.
			f.uow.threadStore = &fakeThreadStore{getResult: &model.Thread{ID: f.threadID, DomainID: 1, BotControllerID: ptr(uuid.New())}}

			sender := &MessageService{tagHooks: &fakeTagHooks{}, logger: logger, uow: f.uow, providersAdapter: providers}
			from := tc.sender(f)
			in := &dto.SendTextRequest{From: shared.Peer{ID: from}, To: shared.Peer{ID: f.bot}, Body: model.CommandClose.String(), DomainID: 1}
			thread := &model.Thread{ID: f.threadID}

			_, err := sender.runCommand(t.Context(), in, NewCloseCommand(threader, threader, logger), newCommandRequest(thread, in))
			require.NoError(t, err)

			require.Equal(t, 1, threader.releaseCalls, "the bot is stopped for any sender")
			assert.Equal(t, tc.wantClosed, threader.lastReleaseRequest.All, "only the customer's /close stops every bot")

			saved := messageStore.lastSavedSystemMessage
			require.NotNil(t, saved)
			assert.Equal(t, open, saved.ConversationID, "bot_stopped is saved in the conversation that was open")

			conv, err := f.convs.Get(t.Context(), *open, 1)
			require.NoError(t, err)

			if !tc.wantClosed {
				assert.True(t, conv.IsOpen())
				assert.Empty(t, threader.removeRequests)
				assert.Empty(t, f.closedEvents())
				assert.Empty(t, providers.sent)

				return
			}

			require.NotNil(t, conv.CloseReason)
			assert.Equal(t, model.ConversationCloseReasonClientLeave, *conv.CloseReason)

			require.Len(t, threader.removeRequests, 1)
			assert.Equal(t, dto.RemoveAgentsRequest{
				ThreadID:           f.threadID,
				DomainID:           1,
				InitiatorContactID: from,
				Reason:             string(model.ConversationCloseReasonClientLeave),
			}, *threader.removeRequests[0])
			assert.Equal(t, []*model.Message{leave}, providers.sent, "the agents' leave messages reach external providers")

			closed := f.closedEvents()
			require.Len(t, closed, 1)
			assert.Equal(t, event.ConversationClosed{
				ConversationID: *open,
				ThreadID:       f.threadID,
				DomainID:       1,
				Reason:         string(model.ConversationCloseReasonClientLeave),
				OccurredAt:     *conv.ClosedAt,
			}, *closed[0])
		})
	}
}

// The customer's /close after the conversation closed still stops every bot
// and removes the agents; there is nothing left to close.
func TestCloseCommand_Execute_CustomerWithoutOpenConversation(t *testing.T) {
	t.Parallel()

	f := newConversationFixture(t)
	open := f.send(t, f.customer, model.MessageTypeText).ConversationID
	require.NotNil(t, open)
	require.NoError(t, closeConversation(t.Context(), f.uow, *open, 1, model.ConversationCloseReasonFlowEnd))

	threader := &fakeThreadManager{}
	messageStore := &fakeMessageStore{}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	f.uow.messageStore = messageStore

	sender := &MessageService{tagHooks: &fakeTagHooks{}, logger: logger, uow: f.uow, providersAdapter: &sentRecorder{}}
	in := &dto.SendTextRequest{From: shared.Peer{ID: f.customer}, To: shared.Peer{ID: f.bot}, Body: model.CommandClose.String(), DomainID: 1}

	thread := &model.Thread{ID: f.threadID, Members: []*model.ThreadDialog{
		{BaseModel: shared.BaseModel{ID: uuid.New()}, ContactID: f.customer, ThreadRole: model.RoleOwner},
		{BaseModel: shared.BaseModel{ID: uuid.New()}, ContactID: f.bot, ThreadRole: model.RoleOwner, IsBot: true},
		{BaseModel: shared.BaseModel{ID: uuid.New()}, ContactID: f.agent, ThreadRole: model.RoleMember},
	}}

	_, err := sender.runCommand(t.Context(), in, NewCloseCommand(threader, threader, logger), newCommandRequest(thread, in))
	require.NoError(t, err)

	require.NotNil(t, threader.lastReleaseRequest)
	assert.True(t, threader.lastReleaseRequest.All)
	assert.Len(t, threader.removeRequests, 1)
	assert.Len(t, f.closedEvents(), 1, "only the earlier close is announced")

	saved := messageStore.lastSavedSystemMessage
	require.NotNil(t, saved)
	assert.Nil(t, saved.ConversationID, "bot_stopped belongs to no conversation")

	to := make([]uuid.UUID, 0, len(saved.To))
	for _, m := range saved.To {
		to = append(to, m.ContactID)
	}

	assert.Equal(t, []uuid.UUID{f.customer}, to, "bot_stopped is not sent to the removed agent")
}
