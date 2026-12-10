//go:build integration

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

	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/domain/shared"
	"github.com/webitel/im-thread-service/internal/service/dto"
)

// Closing a conversation when the last one holding it leaves, on a real
// Postgres (see conversation_close_integration_test.go).
//
//	POSTGRES_DSN=postgres://... go test -tags=integration -run 'Leave|Transfer|HandBack' ./internal/service/ -count=1 -v

// agentJoins adds an agent to the thread as the contact center does and
// returns its dialog; the agent takes the thread over from the bot.
func (f *closeIT) agentJoins(t *testing.T, outbox *fakeOutboxStore) uuid.UUID {
	t.Helper()

	dialog, err := f.threads(outbox, nil).AddMember(t.Context(), &dto.AddMemberRequest{
		ThreadID:           f.threadID,
		NewMemberContactID: uuid.New(),
		NewMemberRole:      model.RoleMember,
		DomainID:           itConversationDomainID,
		SystemCall:         true,
	})
	require.NoError(t, err)

	return dialog
}

// leave removes dialog from the thread as the contact center does at the end
// of an attempt.
func (f *closeIT) leave(ctx context.Context, svc *ThreadManagementService, dialog uuid.UUID) error {
	return svc.RemoveMember(ctx, &dto.RemoveMemberRequest{TargetMemberID: dialog, SystemCall: true})
}

// flowEnded reports whether conv records that its owner flow ended.
func (f *closeIT) flowEnded(t *testing.T, conv uuid.UUID) bool {
	t.Helper()

	var ended bool
	require.NoError(t, f.pool.QueryRow(t.Context(), `select flow_ended_at is not null from im_thread.conversation where id = $1`, conv).Scan(&ended))

	return ended
}

func (f *closeIT) contactOf(t *testing.T, dialog uuid.UUID) uuid.UUID {
	t.Helper()

	var contact uuid.UUID
	require.NoError(t, f.pool.QueryRow(t.Context(), `select member_id from im_thread.thread_dialog where id = $1`, dialog).Scan(&contact))

	return contact
}

func TestRemoveMember_LastAgentLeaves_Integration(t *testing.T) {
	agentLeave := ptr(string(model.ConversationCloseReasonAgentLeave))

	t.Run("after the owner flow ended: closed with agent_leave", func(t *testing.T) {
		f := newCloseIT(t)
		outbox := &fakeOutboxStore{}
		svc := f.threads(outbox, nil)

		conv, err := f.customerWrites(t.Context(), outbox, nil)
		require.NoError(t, err)
		require.NotNil(t, conv)

		agent := f.agentJoins(t, outbox)

		require.NoError(t, f.complete(t.Context(), svc, f.botDialog))
		require.Nil(t, f.closeReason(t, *conv), "the agent holds the conversation")
		require.True(t, f.flowEnded(t, *conv))

		require.NoError(t, f.leave(t.Context(), svc, agent))
		assert.Equal(t, agentLeave, f.closeReason(t, *conv))
		assert.Equal(t, []string{*agentLeave}, closedReasons(outbox))

		var leftIn *uuid.UUID
		require.NoError(t, f.pool.QueryRow(t.Context(), `
			select m.conversation_id from im_message.messages m
			join im_message.system_messages s on s.message_id = m.id
			where m.thread_id = $1 and s.type = $2`, f.threadID, memberRemovedSystemMessageType).Scan(&leftIn))
		assert.Equal(t, conv, leftIn, "the leave message is stored in the conversation it closed")

		assert.Equal(t, codes.NotFound, errors.Code(f.leave(t.Context(), svc, agent)), "leaving twice")
		assert.Len(t, closedReasons(outbox), 1, "closes it once")
	})

	t.Run("while the owner flow runs: kept open, the flow's end closes it", func(t *testing.T) {
		f := newCloseIT(t)
		outbox := &fakeOutboxStore{}
		svc := f.threads(outbox, nil)

		conv, err := f.customerWrites(t.Context(), outbox, nil)
		require.NoError(t, err)

		agent := f.agentJoins(t, outbox)

		require.NoError(t, f.leave(t.Context(), svc, agent))
		require.Nil(t, f.closeReason(t, *conv), "the owner flow goes on after the queue")

		require.NoError(t, f.complete(t.Context(), svc, f.botDialog))
		assert.Equal(t, ptr(string(model.ConversationCloseReasonFlowEnd)), f.closeReason(t, *conv))
	})

	t.Run("another agent of the conversation stays: open until it leaves too", func(t *testing.T) {
		f := newCloseIT(t)
		outbox := &fakeOutboxStore{}
		svc := f.threads(outbox, nil)

		conv, err := f.customerWrites(t.Context(), outbox, nil)
		require.NoError(t, err)

		first, second := f.agentJoins(t, outbox), f.agentJoins(t, outbox)
		require.NoError(t, f.complete(t.Context(), svc, f.botDialog))

		require.NoError(t, f.leave(t.Context(), svc, first))
		require.Nil(t, f.closeReason(t, *conv))

		require.NoError(t, f.leave(t.Context(), svc, second))
		assert.Equal(t, agentLeave, f.closeReason(t, *conv))
	})

	t.Run("an agent left over from an earlier conversation does not hold it", func(t *testing.T) {
		f := newCloseIT(t)
		outbox := &fakeOutboxStore{}
		svc := f.threads(outbox, nil)

		earlier := f.agentJoins(t, outbox)
		f.exec(t, `update im_thread.thread_dialog set created_at = now() - interval '1 hour' where id = $1`, earlier)

		conv, err := f.customerWrites(t.Context(), outbox, nil)
		require.NoError(t, err)

		current := f.agentJoins(t, outbox)
		require.NoError(t, f.complete(t.Context(), svc, f.botDialog))
		require.Nil(t, f.closeReason(t, *conv))

		require.NoError(t, f.leave(t.Context(), svc, current))
		assert.Equal(t, agentLeave, f.closeReason(t, *conv), "the earlier agent is still in the thread")
	})

	t.Run("a transient bot holds it until it completes", func(t *testing.T) {
		f := newCloseIT(t)
		outbox := &fakeOutboxStore{}
		svc := f.threads(outbox, nil)

		conv, err := f.customerWrites(t.Context(), outbox, nil)
		require.NoError(t, err)

		agent := f.agentJoins(t, outbox)
		transient := f.transientTakesOver(t)

		require.NoError(t, f.complete(t.Context(), svc, f.botDialog))
		require.NoError(t, f.leave(t.Context(), svc, agent))
		require.Nil(t, f.closeReason(t, *conv), "the transient bot holds it")

		require.NoError(t, f.complete(t.Context(), svc, transient))
		assert.Equal(t, agentLeave, f.closeReason(t, *conv))
	})

	t.Run("a removed transient bot was the last to hold it", func(t *testing.T) {
		f := newCloseIT(t)
		outbox := &fakeOutboxStore{}
		svc := f.threads(outbox, nil)

		conv, err := f.customerWrites(t.Context(), outbox, nil)
		require.NoError(t, err)

		transient := f.transientTakesOver(t)
		require.NoError(t, f.complete(t.Context(), svc, f.botDialog))
		require.Nil(t, f.closeReason(t, *conv))

		require.NoError(t, f.leave(t.Context(), svc, transient))
		assert.Equal(t, agentLeave, f.closeReason(t, *conv))
	})

	t.Run("the owner bot handing the thread to an agent ends its flow", func(t *testing.T) {
		f := newCloseIT(t)
		outbox := &fakeOutboxStore{}
		svc := f.threads(outbox, nil)
		svc.privacyChecker = fakePrivacyChecker{}

		conv, err := f.customerWrites(t.Context(), outbox, nil)
		require.NoError(t, err)

		f.memberRow(t, f.botDialog)
		f.exec(t, `update im_thread.thread_permission set can_add_members = true where thread_dialog_id = $1`, f.botDialog)

		agent, err := svc.Transfer(t.Context(), &dto.TransferThreadRequest{
			ThreadID:           f.threadID,
			InitiatorContactID: f.bot,
			NewMemberContactID: uuid.New(),
			NewMemberRole:      model.RoleMember,
		})
		require.NoError(t, err)
		require.Nil(t, f.closeReason(t, *conv), "the agent holds it")
		require.True(t, f.flowEnded(t, *conv))

		require.NoError(t, f.leave(t.Context(), svc, agent))
		assert.Equal(t, agentLeave, f.closeReason(t, *conv))
	})
}

// memberRow adds the permissions and settings RemoveMember reads for a
// dialog inserted directly.
func (f *closeIT) memberRow(t *testing.T, dialog uuid.UUID) {
	t.Helper()

	f.exec(t, `insert into im_thread.thread_permission (thread_id, thread_dialog_id) values ($1, $2)`, f.threadID, dialog)
	f.exec(t, `insert into im_thread.direct_settings (thread_dialog_id, domain_id, title) values ($1, $2, 'synthetic')`, dialog, itConversationDomainID)
}

// transientTakesOver puts an auto_leave bot over the owner bot and returns its dialog.
func (f *closeIT) transientTakesOver(t *testing.T) uuid.UUID {
	t.Helper()

	transient := uuid.New()
	f.exec(t, `insert into im_thread.thread_dialog (id, domain_id, thread_id, member_id, thread_role, is_bot, auto_leave) values ($1, $2, $3, $4, $5, true, true)`,
		transient, itConversationDomainID, f.threadID, uuid.New(), int(model.RoleMember))
	f.memberRow(t, transient)
	f.exec(t, `insert into im_thread.bot_control_stack (thread_id, member_id, position) values ($1, $2, 1)`, f.threadID, transient)
	f.exec(t, `update im_thread.thread set bot_controller_id = $1 where id = $2`, transient, f.threadID)

	return transient
}

// An agent transferring the thread to another agent keeps the conversation:
// the new agent is in the thread before the initiator leaves.
func TestTransfer_ToAnotherAgent_Integration(t *testing.T) {
	f := newCloseIT(t)
	ctx := t.Context()
	outbox := &fakeOutboxStore{}
	svc := f.threads(outbox, nil)
	svc.privacyChecker = fakePrivacyChecker{}

	conv, err := f.customerWrites(ctx, outbox, nil)
	require.NoError(t, err)

	agent := f.agentJoins(t, outbox)
	f.exec(t, `update im_thread.thread_permission set can_add_members = true where thread_dialog_id = $1`, agent)
	require.NoError(t, f.complete(ctx, svc, f.botDialog))

	next, err := svc.Transfer(ctx, &dto.TransferThreadRequest{
		ThreadID:           f.threadID,
		InitiatorContactID: f.contactOf(t, agent),
		NewMemberContactID: uuid.New(),
		NewMemberRole:      model.RoleMember,
	})
	require.NoError(t, err)
	require.Nil(t, f.closeReason(t, *conv), "the new agent holds it")

	require.NoError(t, f.leave(ctx, svc, next))
	assert.Equal(t, ptr(string(model.ConversationCloseReasonAgentLeave)), f.closeReason(t, *conv))
}

// An agent handing the thread back to the owner bot gives the conversation to
// an owner flow again: its end closes it, not the agent leaving.
func TestHandBackToBot_ClearsFlowEnded_Integration(t *testing.T) {
	f := newCloseIT(t)
	ctx := t.Context()
	outbox := &fakeOutboxStore{}
	svc := f.threads(outbox, nil)

	conv, err := f.customerWrites(ctx, outbox, nil)
	require.NoError(t, err)

	agent := f.agentJoins(t, outbox)
	require.NoError(t, f.complete(ctx, svc, f.botDialog))
	require.True(t, f.flowEnded(t, *conv))

	require.NoError(t, svc.HandBackToBot(ctx, &dto.HandBackToBotRequest{
		ThreadID:           f.threadID,
		InitiatorContactID: f.contactOf(t, agent),
		DomainID:           itConversationDomainID,
	}))
	assert.False(t, f.flowEnded(t, *conv))

	require.NoError(t, f.leave(ctx, svc, agent))
	require.Nil(t, f.closeReason(t, *conv), "an owner flow may run in it again")

	require.NoError(t, f.complete(ctx, svc, f.botDialog))
	assert.Equal(t, ptr(string(model.ConversationCloseReasonFlowEnd)), f.closeReason(t, *conv))
}

// A transient bot taking the thread back does not resume the owner flow: the
// conversation still ends when that bot completes.
func TestHandBackToBot_TransientBot_KeepsFlowEnded_Integration(t *testing.T) {
	f := newCloseIT(t)
	ctx := t.Context()
	outbox := &fakeOutboxStore{}
	svc := f.threads(outbox, nil)

	conv, err := f.customerWrites(ctx, outbox, nil)
	require.NoError(t, err)

	transient := f.transientTakesOver(t)
	require.NoError(t, f.complete(ctx, svc, f.botDialog))
	require.True(t, f.flowEnded(t, *conv))

	// The agent takes the thread over from the transient bot and hands it back.
	agent := f.agentJoins(t, outbox)

	require.NoError(t, svc.HandBackToBot(ctx, &dto.HandBackToBotRequest{
		ThreadID:           f.threadID,
		InitiatorContactID: f.contactOf(t, agent),
		DomainID:           itConversationDomainID,
	}))
	assert.True(t, f.flowEnded(t, *conv), "the owner flow is still over")

	require.NoError(t, f.complete(ctx, svc, transient))
	assert.Equal(t, ptr(string(model.ConversationCloseReasonAgentLeave)), f.closeReason(t, *conv))
}

// An agent's /close ends the conversation as the customer's does: every bot
// stops, the agents leave, and the conversation closes with agent_leave.
func TestCloseCommand_AgentEndsConversation_Integration(t *testing.T) {
	f := newCloseIT(t)
	ctx := t.Context()
	outbox := &fakeOutboxStore{}
	svc := f.threads(outbox, nil)

	conv, err := f.customerWrites(ctx, outbox, nil)
	require.NoError(t, err)

	agent, other := f.agentJoins(t, outbox), f.agentJoins(t, outbox)
	agentContact := f.contactOf(t, agent)

	// The agent hands the thread back, so the bot controls it, and then stops the bot.
	require.NoError(t, svc.HandBackToBot(ctx, &dto.HandBackToBotRequest{
		ThreadID:           f.threadID,
		InitiatorContactID: agentContact,
		DomainID:           itConversationDomainID,
	}))

	from, to := shared.Peer{ID: agentContact, Type: shared.PeerContact}, shared.Peer{ID: f.customer, Type: shared.PeerContact}

	thread, err := f.uow.ThreadStore().ResolveThread(ctx, model.ResolveThreadQuery{From: from, To: to})
	require.NoError(t, err)
	require.NotNil(t, thread)
	require.NotNil(t, thread.BotControllerID, "the bot controls the thread")

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	closed := &fakeOutboxStore{}
	messages := &MessageService{
		logger:           logger,
		tagHooks:         &fakeTagHooks{},
		uow:              recordingOutboxUoW{UnitOfWork: f.uow, outbox: closed},
		providersAdapter: &sentRecorder{},
	}

	in := &dto.SendTextRequest{From: from, To: to, Body: model.CommandClose.String(), DomainID: itConversationDomainID, SendID: uuid.NewString()}

	cmd, req, ok := NewCommandDispatcher([]Command{NewCloseCommand(f.threads(closed, nil), f.threads(closed, nil), logger)}).Match(thread, in)
	require.True(t, ok)

	_, err = messages.runCommand(ctx, in, cmd, req)
	require.NoError(t, err)

	assert.Equal(t, ptr(string(model.ConversationCloseReasonAgentLeave)), f.closeReason(t, *conv))
	assert.Equal(t, []string{string(model.ConversationCloseReasonAgentLeave)}, closedReasons(closed))

	released := findReleasedEvent(closed)
	require.NotNil(t, released, "the owner bot is told to stop")
	assert.Equal(t, f.botDialog, released.MemberID)

	var onStack, agentsLeft int
	require.NoError(t, f.pool.QueryRow(ctx, `select count(*) from im_thread.bot_control_stack where thread_id = $1`, f.threadID).Scan(&onStack))
	assert.Zero(t, onStack, "no bot is left on the control stack")

	require.NoError(t, f.pool.QueryRow(ctx, `
		select count(*) from im_thread.thread_dialog
		where id = any($1) and deleted_at is not null and leave_reason = $2`,
		[]uuid.UUID{agent, other}, string(model.ConversationCloseReasonAgentLeave)).Scan(&agentsLeft))
	assert.Equal(t, 2, agentsLeft, "every agent left the thread")
}

// The owner flow's end and the last agent leaving lock the thread, so the
// conversation closes once whichever comes first.
func TestLastAgentLeave_ThreadLock_Integration(t *testing.T) {
	t.Run("the agent leaves while the owner flow's end commits", func(t *testing.T) {
		f := newCloseIT(t)
		outboxA, outboxB := &fakeOutboxStore{}, &fakeOutboxStore{}

		conv, err := f.customerWrites(t.Context(), outboxA, nil)
		require.NoError(t, err)

		agent := f.agentJoins(t, outboxA)

		release, completed := held(t, func(hold func()) error {
			return f.complete(t.Context(), f.threads(outboxA, hold), f.botDialog)
		})

		left := make(chan error, 1)

		go func() { left <- f.leave(t.Context(), f.threads(outboxB, nil), agent) }()

		f.requireWaitingForLock(t, "the removal waits for the thread lock")
		release()

		require.NoError(t, <-completed)
		require.NoError(t, <-left)

		assert.Equal(t, ptr(string(model.ConversationCloseReasonAgentLeave)), f.closeReason(t, *conv))
		assert.Len(t, closedReasons(outboxA, outboxB), 1)
	})

	t.Run("the owner flow ends while the agent's removal commits", func(t *testing.T) {
		f := newCloseIT(t)
		outboxA, outboxB := &fakeOutboxStore{}, &fakeOutboxStore{}

		conv, err := f.customerWrites(t.Context(), outboxA, nil)
		require.NoError(t, err)

		agent := f.agentJoins(t, outboxA)

		release, left := held(t, func(hold func()) error {
			return f.leave(t.Context(), f.threads(outboxA, hold), agent)
		})

		completed := make(chan error, 1)

		go func() { completed <- f.complete(t.Context(), f.threads(outboxB, nil), f.botDialog) }()

		f.requireWaitingForLock(t, "the completion waits for the thread lock")
		release()

		require.NoError(t, <-left)
		require.NoError(t, <-completed)

		assert.Equal(t, ptr(string(model.ConversationCloseReasonFlowEnd)), f.closeReason(t, *conv))
		assert.Len(t, closedReasons(outboxA, outboxB), 1)
	})

	t.Run("the last two agents leave together", func(t *testing.T) {
		f := newCloseIT(t)
		outboxA, outboxB := &fakeOutboxStore{}, &fakeOutboxStore{}

		conv, err := f.customerWrites(t.Context(), outboxA, nil)
		require.NoError(t, err)

		first, second := f.agentJoins(t, outboxA), f.agentJoins(t, outboxA)
		require.NoError(t, f.complete(t.Context(), f.threads(outboxA, nil), f.botDialog))

		release, firstLeft := held(t, func(hold func()) error {
			return f.leave(t.Context(), f.threads(outboxA, hold), first)
		})

		secondLeft := make(chan error, 1)

		go func() { secondLeft <- f.leave(t.Context(), f.threads(outboxB, nil), second) }()

		f.requireWaitingForLock(t, "the second removal waits for the thread lock")
		release()

		require.NoError(t, <-firstLeft)
		require.NoError(t, <-secondLeft)

		assert.Equal(t, ptr(string(model.ConversationCloseReasonAgentLeave)), f.closeReason(t, *conv))
		assert.Len(t, closedReasons(outboxA, outboxB), 1)
	})

	t.Run("one agent removed twice at once", func(t *testing.T) {
		f := newCloseIT(t)
		outboxA, outboxB := &fakeOutboxStore{}, &fakeOutboxStore{}

		conv, err := f.customerWrites(t.Context(), outboxA, nil)
		require.NoError(t, err)

		agent := f.agentJoins(t, outboxA)
		require.NoError(t, f.complete(t.Context(), f.threads(outboxA, nil), f.botDialog))

		release, firstLeft := held(t, func(hold func()) error {
			return f.leave(t.Context(), f.threads(outboxA, hold), agent)
		})

		secondLeft := make(chan error, 1)

		go func() { secondLeft <- f.leave(t.Context(), f.threads(outboxB, nil), agent) }()

		f.requireWaitingForLock(t, "the second removal waits for the thread lock")
		release()

		require.NoError(t, <-firstLeft)
		assert.Equal(t, codes.NotFound, errors.Code(<-secondLeft), "the second finds the agent gone")

		assert.Equal(t, ptr(string(model.ConversationCloseReasonAgentLeave)), f.closeReason(t, *conv))
		assert.Len(t, closedReasons(outboxA, outboxB), 1)
	})
}
