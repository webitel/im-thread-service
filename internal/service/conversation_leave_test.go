package service

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/domain/shared"
	"github.com/webitel/im-thread-service/internal/service/dto"
)

// flowEnds records that the owner flow of the fixture's conversation ended.
func (f *closeFixture) flowEnds(t *testing.T) {
	t.Helper()

	require.NoError(t, f.convs.MarkFlowEnded(t.Context(), f.convID, 1))
}

func TestCloseAfterLeave(t *testing.T) {
	t.Parallel()

	ownerLeaves := func(f *closeFixture) (uuid.UUID, bool) { return f.ownerBot, true }
	someoneLeaves := func(*closeFixture) (uuid.UUID, bool) { return uuid.New(), false }
	botLeaves := func(*closeFixture) (uuid.UUID, bool) { return uuid.New(), true }

	cases := []struct {
		name      string
		flowEnded bool
		// leaving is who left the thread.
		leaving func(f *closeFixture) (uuid.UUID, bool)
		// agentJoined keeps an agent who joined that long after the
		// conversation opened; nil keeps none.
		agentJoined *time.Duration
		extraBot    bool
		// removedBot leaves the control stack entry of a bot no longer in the thread.
		removedBot bool
		want       model.ConversationCloseReason
		wantMarked bool
	}{
		{name: "the last agent after the owner flow ended", flowEnded: true, leaving: someoneLeaves, want: model.ConversationCloseReasonAgentLeave},
		{name: "an agent while the owner flow runs", leaving: someoneLeaves},
		{name: "an agent while another agent of it stays", flowEnded: true, leaving: someoneLeaves, agentJoined: ptr(time.Duration(0))},
		{name: "an agent while only an earlier agent stays", flowEnded: true, leaving: someoneLeaves, agentJoined: ptr(-time.Second), want: model.ConversationCloseReasonAgentLeave},
		{name: "an agent while a transient bot works", flowEnded: true, leaving: someoneLeaves, extraBot: true},
		{name: "an agent while only a removed transient bot is left on the stack", flowEnded: true, leaving: someoneLeaves, removedBot: true, want: model.ConversationCloseReasonAgentLeave},
		{name: "a transient bot, the last one holding it", flowEnded: true, leaving: botLeaves, want: model.ConversationCloseReasonAgentLeave},
		{name: "a transient bot while the owner flow runs", leaving: botLeaves},
		{name: "the owner bot with nobody holding it", leaving: ownerLeaves, want: model.ConversationCloseReasonFlowEnd},
		{name: "the owner bot while an agent holds it", leaving: ownerLeaves, agentJoined: ptr(time.Duration(0)), wantMarked: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newCloseFixture(t)

			if tc.flowEnded {
				f.flowEnds(t)
			}

			if tc.agentJoined != nil {
				f.dialogs.quickViewResult = append(f.dialogs.quickViewResult,
					f.member(f.agent, model.RoleMember, false, f.openedAt.Add(*tc.agentJoined)))
			}

			if tc.extraBot {
				f.botOnStack(uuid.New(), 1)
			}

			if tc.removedBot {
				f.stack.stackResult = append(f.stack.stackResult, &model.BotControlStackEntry{MemberID: ptr(uuid.New()), Position: 1})
			}

			member, isBot := tc.leaving(f)
			require.NoError(t, closeAfterLeave(t.Context(), f.uow, f.threadID, 1, member, isBot))

			f.requireClosed(t, tc.want)

			if tc.wantMarked {
				conv, err := f.convs.Get(t.Context(), f.convID, 1)
				require.NoError(t, err)
				assert.NotNil(t, conv.FlowEndedAt)
			}
		})
	}
}

func TestCloseIfFlowEnded(t *testing.T) {
	t.Parallel()

	t.Run("the owner flow ended, nobody holds it", func(t *testing.T) {
		t.Parallel()

		f := newCloseFixture(t)
		f.flowEnds(t)
		f.thread.BotControllerID = &f.ownerBot

		require.NoError(t, closeIfFlowEnded(t.Context(), f.uow, f.threadID, 1))
		f.requireClosed(t, model.ConversationCloseReasonAgentLeave)
	})

	t.Run("the owner flow runs", func(t *testing.T) {
		t.Parallel()

		f := newCloseFixture(t)
		f.thread.BotControllerID = &f.ownerBot

		require.NoError(t, closeIfFlowEnded(t.Context(), f.uow, f.threadID, 1))
		f.requireClosed(t, "")
	})

	t.Run("no open conversation", func(t *testing.T) {
		t.Parallel()

		f := newCloseFixture(t)
		require.NoError(t, closeConversation(t.Context(), f.uow, f.convID, 1, model.ConversationCloseReasonClientLeave))

		require.NoError(t, closeIfFlowEnded(t.Context(), f.uow, f.threadID, 1))
		f.requireClosed(t, model.ConversationCloseReasonClientLeave)
	})
}

// An agent's /close that leaves no bot in control ends the owner flow; one
// that hands control back to the owner bot does not.
func TestCloseCommand_AgentEndsOwnerFlow(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		// botControls is whether a bot controls the thread after the release.
		botControls bool
		flowEnded   bool
		agentJoined *time.Duration
		want        model.ConversationCloseReason
		wantMarked  bool
	}{
		{name: "the agent holds it: open until the agent leaves", agentJoined: ptr(time.Duration(0)), wantMarked: true},
		{name: "nobody holds it: closed", want: model.ConversationCloseReasonAgentLeave},
		{name: "the owner bot took over from a stopped transient bot", botControls: true, agentJoined: ptr(time.Duration(0))},
		{name: "the owner bot took over after the owner flow ended: its new flow owns it", botControls: true, flowEnded: true, agentJoined: ptr(time.Duration(0))},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newCloseFixture(t)
			f.stack.stackResult = nil

			if tc.flowEnded {
				f.flowEnds(t)
			}

			if tc.botControls {
				f.thread.BotControllerID = &f.ownerBot
			}

			if tc.agentJoined != nil {
				f.dialogs.quickViewResult = append(f.dialogs.quickViewResult,
					f.member(f.agent, model.RoleMember, false, f.openedAt.Add(*tc.agentJoined)))
			}

			threader := &fakeThreadManager{}
			cmd := NewCloseCommand(threader, threader, slog.New(slog.NewTextHandler(io.Discard, nil)))
			in := &dto.SendTextRequest{From: shared.Peer{ID: f.agent}, To: shared.Peer{ID: f.customer}, Body: model.CommandClose.String(), DomainID: 1}

			_, err := cmd.Execute(t.Context(), f.uow, newCommandRequest(&model.Thread{ID: f.threadID}, in))
			require.NoError(t, err)

			require.Equal(t, 1, threader.releaseCalls)
			assert.False(t, threader.lastReleaseRequest.All, "only the bot is stopped")

			f.requireClosed(t, tc.want)

			conv, err := f.convs.Get(t.Context(), f.convID, 1)
			require.NoError(t, err)
			assert.Equal(t, tc.wantMarked, conv.FlowEndedAt != nil)
		})
	}
}

// The thread manager closes, marks and unmarks the conversation where a
// member or a bot leaves; the tests below fail once one of those calls is
// gone.

func TestRemoveMember_Conversation(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		flowEnded bool
		want      model.ConversationCloseReason
	}{
		{name: "the last agent after the owner flow ended", flowEnded: true, want: model.ConversationCloseReasonAgentLeave},
		{name: "an agent while the owner flow runs"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newCloseFixture(t)

			if tc.flowEnded {
				f.flowEnds(t)
			}

			messages := &fakeMessageStore{}
			f.uow.messageStore = messages
			f.dialogs.targetPair = &model.ThreadDialogExtended{
				BaseModel:  shared.BaseModel{ID: uuid.New(), DomainID: 1},
				ContactID:  f.agent,
				ThreadID:   f.threadID,
				ThreadRole: model.RoleMember,
			}

			svc := &ThreadManagementService{tagHooks: &fakeTagHooks{}, uow: f.uow}

			require.NoError(t, svc.RemoveMember(t.Context(), &dto.RemoveMemberRequest{TargetMemberID: f.dialogs.targetPair.ID, SystemCall: true}))

			f.requireClosed(t, tc.want)

			require.NotNil(t, messages.lastSavedSystemMessage)
			assert.Equal(t, &f.convID, messages.lastSavedSystemMessage.ConversationID, "the leave message is stored in the conversation before it closes")
		})
	}
}

// The owner bot handing the thread to an agent leaves it: its flow ends in
// the conversation, which the agent now holds.
func TestTransfer_OwnerBotHandoff_EndsOwnerFlow(t *testing.T) {
	t.Parallel()

	f := newCloseFixture(t)
	f.uow.messageStore = &fakeMessageStore{}
	f.dialogs.fullViewResult = []*model.ThreadDialogExtended{{
		BaseModel:   shared.BaseModel{ID: f.ownerBot, DomainID: 1},
		ContactID:   f.bot,
		ThreadID:    f.threadID,
		ThreadRole:  model.RoleOwner,
		IsBot:       true,
		Permissions: model.ThreadPermissions{CanAddMembers: true},
	}}
	// The agent is in the thread by the time the owner bot has left it.
	f.dialogs.quickViewResult = append(f.dialogs.quickViewResult, f.member(f.agent, model.RoleMember, false, f.openedAt))

	svc := &ThreadManagementService{tagHooks: &fakeTagHooks{}, uow: f.uow, privacyChecker: fakePrivacyChecker{}}

	_, err := svc.Transfer(t.Context(), &dto.TransferThreadRequest{
		ThreadID:           f.threadID,
		InitiatorContactID: f.bot,
		NewMemberContactID: f.agent,
		NewMemberRole:      model.RoleMember,
	})
	require.NoError(t, err)

	f.requireClosed(t, "")

	conv, err := f.convs.Get(t.Context(), f.convID, 1)
	require.NoError(t, err)
	assert.NotNil(t, conv.FlowEndedAt, "the agent leaving closes it")
}

// Handing the thread back to the owner bot gives the conversation to an owner
// flow again: under the thread lock the mark is cleared, so an agent leaving
// no longer closes it. A transient bot taking the thread back keeps the mark.
func TestHandBackToBot_Conversation(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		// transient hands the thread back to a transient bot on top of the
		// control stack instead of the owner bot.
		transient bool
		// noBot leaves the thread without a bot to hand it back to.
		noBot      bool
		wantErr    bool
		wantMarked bool
	}{
		{name: "the owner bot takes the thread back: the mark is cleared"},
		{name: "a transient bot takes the thread back: the mark stays", transient: true, wantMarked: true},
		{name: "no bot to hand it back to: the mark stays", noBot: true, wantErr: true, wantMarked: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newCloseFixture(t)
			f.flowEnds(t)

			f.dialogs.fullViewResult = []*model.ThreadDialogExtended{{
				BaseModel:  shared.BaseModel{ID: uuid.New(), DomainID: 1},
				ContactID:  f.agent,
				ThreadID:   f.threadID,
				ThreadRole: model.RoleMember,
			}}

			if !tc.noBot {
				controller := f.ownerBot
				if tc.transient {
					controller = uuid.New()
				}

				f.stack.restoreEntry = &model.BotControlStackEntry{MemberID: &controller, ContactID: f.bot, DomainID: 1}
				// RestoreController points the thread at the bot it restored.
				f.thread.BotControllerID = &controller
			}

			var locked bool

			f.uow.threadStore = &fakeThreadStore{getResult: f.thread, onLock: func(*fakeThreadStore) {
				locked = true

				assert.Zero(t, f.stack.restoreCalls, "the thread is locked before control changes")
			}}

			svc := &ThreadManagementService{tagHooks: &fakeTagHooks{}, uow: f.uow}

			err := svc.HandBackToBot(t.Context(), &dto.HandBackToBotRequest{ThreadID: f.threadID, InitiatorContactID: f.agent, DomainID: 1})
			require.Equal(t, tc.wantErr, err != nil)
			require.True(t, locked)

			f.requireClosed(t, "")

			conv, err := f.convs.Get(t.Context(), f.convID, 1)
			require.NoError(t, err)
			assert.Equal(t, tc.wantMarked, conv.FlowEndedAt != nil)
		})
	}
}
