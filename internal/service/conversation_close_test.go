package service

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/event"
	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/domain/shared"
	"github.com/webitel/im-thread-service/internal/service/dto"
	"github.com/webitel/im-thread-service/internal/store"
)

func (f *conversationFixture) closedEvents() []*event.ConversationClosed {
	var out []*event.ConversationClosed

	for _, p := range f.outbox.published {
		if e, ok := p.event.(*event.ConversationClosed); ok {
			out = append(out, e)
		}
	}

	return out
}

// closeFixture is a conversationFixture with an open conversation and the
// bot control stack and members the closing rules read.
type closeFixture struct {
	*conversationFixture

	openedAt time.Time
	convID   uuid.UUID
	ownerBot uuid.UUID
	stack    *fakeBotControlStore
	dialogs  *fakeThreadDialogStore
	thread   *model.Thread
}

func newCloseFixture(t *testing.T) *closeFixture {
	t.Helper()

	f := &closeFixture{
		conversationFixture: newConversationFixture(t),
		openedAt:            time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		ownerBot:            uuid.New(),
		stack:               &fakeBotControlStore{},
		dialogs:             &fakeThreadDialogStore{},
	}

	f.convs.now = func() time.Time { return f.openedAt }
	f.convID = *f.send(t, f.customer, model.MessageTypeText).ConversationID

	f.stack.stackResult = []*model.BotControlStackEntry{{MemberID: &f.ownerBot}}
	f.dialogs.quickViewResult = []*model.ThreadDialog{
		f.member(f.customer, model.RoleOwner, false, f.openedAt.Add(-time.Hour)),
		f.member(f.bot, model.RoleOwner, true, f.openedAt.Add(-time.Hour)),
	}
	f.thread = &model.Thread{ID: f.threadID, DomainID: 1, OwnerBotID: &f.ownerBot}

	f.uow.botControlStore = f.stack
	f.uow.threadDialogStore = f.dialogs
	f.uow.threadStore = &fakeThreadStore{getResult: f.thread}
	f.uow.messageStore = &fakeMessageStore{}

	return f
}

func (f *closeFixture) member(contactID uuid.UUID, role model.ThreadRole, isBot bool, joinedAt time.Time) *model.ThreadDialog {
	return &model.ThreadDialog{
		BaseModel:  shared.BaseModel{ID: uuid.New(), DomainID: 1, CreatedAt: joinedAt},
		ContactID:  contactID,
		ThreadID:   f.threadID,
		ThreadRole: role,
		IsBot:      isBot,
	}
}

// botOnStack puts a bot that is in the thread on the control stack at position.
func (f *closeFixture) botOnStack(id uuid.UUID, position int) {
	f.stack.stackResult = append(f.stack.stackResult, &model.BotControlStackEntry{MemberID: &id, Position: position})
	f.dialogs.quickViewResult = append(f.dialogs.quickViewResult, &model.ThreadDialog{
		BaseModel:  shared.BaseModel{ID: id, DomainID: 1, CreatedAt: f.openedAt},
		ContactID:  uuid.New(),
		ThreadID:   f.threadID,
		ThreadRole: model.RoleMember,
		IsBot:      true,
	})
}

// requireClosed asserts the conversation is closed with reason and announced
// once; an empty reason asserts it is still open and nothing was announced.
func (f *closeFixture) requireClosed(t *testing.T, reason model.ConversationCloseReason) {
	t.Helper()

	conv, err := f.convs.Get(t.Context(), f.convID, 1)
	require.NoError(t, err)

	closed := f.closedEvents()

	if reason == "" {
		assert.True(t, conv.IsOpen(), "the conversation stays open")
		assert.Empty(t, closed)

		return
	}

	require.NotNil(t, conv.CloseReason, "the conversation is closed")
	assert.Equal(t, reason, *conv.CloseReason)

	require.Len(t, closed, 1)
	assert.Equal(t, event.ConversationClosed{
		ConversationID: f.convID,
		ThreadID:       f.threadID,
		DomainID:       1,
		Reason:         string(reason),
		OccurredAt:     *conv.ClosedAt,
	}, *closed[0])
}

func TestCloseConversation_RepeatedCloseDoesNothing(t *testing.T) {
	t.Parallel()

	f := newCloseFixture(t)

	require.NoError(t, closeConversation(t.Context(), f.uow, f.convID, 1, model.ConversationCloseReasonFlowEnd))
	require.NoError(t, closeConversation(t.Context(), f.uow, f.convID, 1, model.ConversationCloseReasonClientLeave))

	f.requireClosed(t, model.ConversationCloseReasonFlowEnd)
	assert.Equal(t, "im_thread."+f.threadID.String()+".conversation.closed.v1", f.outbox.published[len(f.outbox.published)-1].topic)
}

func TestEndOwnerFlow(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		// extraBot puts a bot besides the owner bot on the control stack.
		extraBot bool
		// agentJoined adds an agent who joined that long after the
		// conversation opened; nil adds none.
		agentJoined *time.Duration
		// botControls puts the owner bot in control, as after an agent
		// handed the thread back.
		botControls bool
		wantClosed  bool
	}{
		{name: "nobody else in it", wantClosed: true},
		{name: "another bot on the stack", extraBot: true},
		{name: "an agent who joined as it opened", agentJoined: ptr(time.Duration(0))},
		{name: "an agent who joined before it", agentJoined: ptr(-time.Second), wantClosed: true},
		{name: "an agent who handed the thread back to the bot", agentJoined: ptr(time.Duration(0)), botControls: true, wantClosed: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newCloseFixture(t)

			if tc.extraBot {
				f.botOnStack(uuid.New(), 1)
			}

			if tc.agentJoined != nil {
				f.dialogs.quickViewResult = append(f.dialogs.quickViewResult,
					f.member(f.agent, model.RoleMember, false, f.openedAt.Add(*tc.agentJoined)))
			}

			if tc.botControls {
				f.thread.BotControllerID = &f.ownerBot
			}

			require.NoError(t, endOwnerFlow(t.Context(), f.uow, f.thread, nil, model.ConversationCloseReasonFlowEnd))

			conv, err := f.convs.Get(t.Context(), f.convID, 1)
			require.NoError(t, err)

			if tc.wantClosed {
				f.requireClosed(t, model.ConversationCloseReasonFlowEnd)
				assert.Nil(t, conv.FlowEndedAt)
			} else {
				f.requireClosed(t, "")
				assert.NotNil(t, conv.FlowEndedAt, "the last one holding it closes it on leaving")
			}
		})
	}
}

func TestEndOwnerFlow_NoneOpen(t *testing.T) {
	t.Parallel()

	f := newCloseFixture(t)
	require.NoError(t, closeConversation(t.Context(), f.uow, f.convID, 1, model.ConversationCloseReasonClientLeave))

	require.NoError(t, endOwnerFlow(t.Context(), f.uow, f.thread, nil, model.ConversationCloseReasonFlowEnd))

	f.requireClosed(t, model.ConversationCloseReasonClientLeave)
}

func TestCompleteBotControl_Conversation(t *testing.T) {
	t.Parallel()

	transient, nested := uuid.New(), uuid.New()

	cases := []struct {
		name string
		// completing is the bot whose schema ended; nil is the owner bot.
		completing *uuid.UUID
		failed     bool
		// names is the conversation the completion names: "open", "other"
		// or none.
		names string
		// stack is the control stack above the owner bot, bottom first;
		// noStack leaves it empty, as after a handover to an agent.
		stack   []uuid.UUID
		noStack bool
		// flowEnded marks the conversation as one whose owner flow had ended.
		flowEnded bool
		want      model.ConversationCloseReason
	}{
		{name: "owner flow ends", want: model.ConversationCloseReasonFlowEnd},
		{name: "owner flow fails", failed: true, want: model.ConversationCloseReasonFlowErr},
		{name: "owner flow names the open conversation", names: "open", want: model.ConversationCloseReasonFlowEnd},
		{name: "owner flow names another conversation", names: "other"},
		{name: "owner flow ends with an empty stack", noStack: true, want: model.ConversationCloseReasonFlowEnd},
		{name: "transient bot hands control back to the owner", completing: &transient, stack: []uuid.UUID{transient}},
		{name: "transient bot below the active one completes", completing: &transient, stack: []uuid.UUID{transient, nested}},
		{name: "transient bot hands control back to a bot below it", completing: &transient, stack: []uuid.UUID{nested, transient}},
		{name: "transient bot was the last to hold it after the owner flow ended", completing: &transient, stack: []uuid.UUID{transient}, flowEnded: true, want: model.ConversationCloseReasonAgentLeave},
		{name: "transient bot completes while another holds it after the owner flow ended", completing: &transient, stack: []uuid.UUID{transient, nested}, flowEnded: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newCloseFixture(t)

			if tc.flowEnded {
				f.flowEnds(t)
			}

			if tc.noStack {
				f.stack.stackResult = nil
			}

			for i, id := range tc.stack {
				f.botOnStack(id, i+1)
			}

			req := &dto.CompleteBotControlRequest{ThreadID: f.threadID, MemberID: f.ownerBot, DomainID: 1, Failed: tc.failed}

			switch tc.names {
			case "open":
				req.ConversationID = &f.convID
			case "other":
				req.ConversationID = ptr(uuid.New())
			}

			if tc.completing != nil {
				req.MemberID = *tc.completing

				// What Pop reports: the bot left below the completing one, else the owner bot.
				below := f.ownerBot
				if tc.stack[0] != req.MemberID {
					below = tc.stack[0]
				}

				f.stack.newTopEntry = &model.BotControlStackEntry{ThreadID: f.threadID, MemberID: &below, DomainID: 1}
			}

			svc := &ThreadManagementService{tagHooks: &fakeTagHooks{}, uow: f.uow}

			require.NoError(t, svc.CompleteBotControl(t.Context(), req))

			f.requireClosed(t, tc.want)
		})
	}
}

// goneThreadStore is a thread store whose thread no longer exists.
type goneThreadStore struct {
	*fakeThreadStore
}

func (goneThreadStore) LockForUpdate(context.Context, uuid.UUID) error {
	return errors.NotFound("thread not found")
}

// A completion from another domain or for a thread that is gone changes
// nothing and is not an error.
func TestCompleteBotControl_ForeignDomainOrGoneThread(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		threads func(f *closeFixture) store.ThreadStore
	}{
		{name: "another domain", threads: func(*closeFixture) store.ThreadStore {
			return &fakeThreadStore{getError: errors.NotFound("thread not found")}
		}},
		{name: "thread is gone", threads: func(f *closeFixture) store.ThreadStore {
			return goneThreadStore{&fakeThreadStore{getResult: f.thread}}
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newCloseFixture(t)
			transient := uuid.New()
			f.botOnStack(transient, 1)
			f.uow.threadStore = tc.threads(f)

			svc := &ThreadManagementService{tagHooks: &fakeTagHooks{}, uow: f.uow}

			for _, member := range []uuid.UUID{f.ownerBot, transient} {
				require.NoError(t, svc.CompleteBotControl(t.Context(), &dto.CompleteBotControlRequest{ThreadID: f.threadID, MemberID: member, DomainID: 2}))
			}

			f.requireClosed(t, "")
			assert.Zero(t, f.stack.popCalls, "the transient bot stays on the stack")
			assert.Len(t, f.stack.stackResult, 2)
		})
	}
}

func TestRemoveAgents(t *testing.T) {
	t.Parallel()

	f := newCloseFixture(t)
	agent, supervisor := f.member(f.agent, model.RoleMember, false, f.openedAt), f.member(uuid.New(), model.RoleSupervisor, false, f.openedAt)
	f.dialogs.quickViewResult = append(f.dialogs.quickViewResult, agent, supervisor)

	hooks := &fakeTagHooks{}
	svc := &ThreadManagementService{tagHooks: hooks, uow: f.uow}

	left, err := svc.RemoveAgents(t.Context(), f.uow, &dto.RemoveAgentsRequest{
		ThreadID:           f.threadID,
		DomainID:           1,
		InitiatorContactID: f.customer,
		Reason:             string(model.ConversationCloseReasonClientLeave),
	})
	require.NoError(t, err)

	assert.Equal(t, []uuid.UUID{agent.ContactID, supervisor.ContactID}, hooks.left, "the customer and the bot stay")
	assert.Zero(t, f.stack.restoreCalls, "bot control is not restored")

	require.Len(t, left, 2)

	var gone []uuid.UUID

	for _, p := range f.outbox.published {
		if e, ok := p.event.(*event.MemberLeft); ok {
			gone = append(gone, e.ContactID)
			assert.Equal(t, string(model.ConversationCloseReasonClientLeave), e.System.Metadata["reason"])
		}
	}

	assert.Equal(t, []uuid.UUID{agent.ContactID, supervisor.ContactID}, gone)

	everyone := f.dialogs.quickViewResult
	assert.Equal(t, everyone, left[0].To, "a leave message reaches the members still in the thread and the one leaving")
	assert.Equal(t, []*model.ThreadDialog{everyone[0], everyone[1], supervisor}, left[1].To, "an agent who is gone gets no later leave message")

	for _, msg := range left {
		assert.Equal(t, memberRemovedSystemMessageType, msg.System.Type)
		assert.Equal(t, f.customer, msg.From.ID, "the customer is the one who removed them")
		assert.Equal(t, &f.convID, msg.ConversationID, "the leave messages stay in the conversation being closed")
	}
}
