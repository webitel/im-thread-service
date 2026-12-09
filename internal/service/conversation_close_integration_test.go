//go:build integration

package service

import (
	"context"
	"io"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/event"
	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/domain/shared"
	"github.com/webitel/im-thread-service/internal/service/dto"
	"github.com/webitel/im-thread-service/internal/store"
	"github.com/webitel/im-thread-service/internal/store/postgres"
)

// Closing a conversation on a real Postgres. The rows are committed (the
// parallel calls must see each other's) and deleted at the end; all data is
// synthetic and outbox events are recorded in memory instead of being written
// for the relay.
//
//	POSTGRES_DSN=postgres://... go test -tags=integration -run 'Close|CompleteBotControl' ./internal/service/ -count=1 -v

// closeIT is a customer thread founded by the customer and its owner bot,
// which controls it.
type closeIT struct {
	pool *pgxpool.Pool
	uow  store.UnitOfWork
	// app is the application_name of the pool's sessions, which tells them
	// apart from other sessions of a shared database.
	app string

	threadID                  uuid.UUID
	customer, bot             uuid.UUID
	customerDialog, botDialog uuid.UUID
}

func newCloseIT(t *testing.T) *closeIT {
	t.Helper()

	dsn := os.Getenv("POSTGRES_DSN")
	if dsn == "" {
		t.Skip("POSTGRES_DSN not set")
	}

	ctx := t.Context()

	f := &closeIT{
		app:            "it-conversation-close-" + uuid.NewString(),
		threadID:       uuid.New(),
		customer:       uuid.New(),
		bot:            uuid.New(),
		customerDialog: uuid.New(),
		botDialog:      uuid.New(),
	}

	cfg, err := pgxpool.ParseConfig(dsn)
	require.NoError(t, err)

	cfg.ConnConfig.RuntimeParams["application_name"] = f.app

	f.pool, err = pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(f.pool.Close)

	f.uow = postgres.NewPgxUnitOfWork(f.pool, watermill.NopLogger{})

	t.Cleanup(func() {
		for _, q := range []string{
			`update im_thread.thread set owner_bot_id = null where id = $1`,
			`delete from im_message.messages where thread_id = $1`,
			`delete from im_thread.conversation where thread_id = $1`,
			`delete from im_thread.thread_dialog where thread_id = $1`,
			`delete from im_thread.thread where id = $1`,
		} {
			if _, err := f.pool.Exec(context.Background(), q, f.threadID); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	})

	f.exec(t, `insert into im_thread.thread (id, domain_id, kind) values ($1, $2, $3)`, f.threadID, itConversationDomainID, int(model.ThreadDirect))
	f.exec(t, `insert into im_thread.thread_dialog (id, domain_id, thread_id, member_id, thread_role) values ($1, $2, $3, $4, $5)`,
		f.customerDialog, itConversationDomainID, f.threadID, f.customer, int(model.RoleOwner))
	f.exec(t, `insert into im_thread.thread_dialog (id, domain_id, thread_id, member_id, thread_role, is_bot) values ($1, $2, $3, $4, $5, true)`,
		f.botDialog, itConversationDomainID, f.threadID, f.bot, int(model.RoleOwner))
	f.exec(t, `insert into im_thread.bot_control_stack (thread_id, member_id, position) values ($1, $2, 0)`, f.threadID, f.botDialog)
	f.exec(t, `update im_thread.thread set owner_bot_id = $1, bot_controller_id = $1 where id = $2`, f.botDialog, f.threadID)

	return f
}

func (f *closeIT) exec(t *testing.T, sql string, args ...any) {
	t.Helper()

	_, err := f.pool.Exec(t.Context(), sql, args...)
	require.NoError(t, err)
}

// threads is the thread service on the real stores; hold is as in
// recordingOutboxUoW.
func (f *closeIT) threads(outbox *fakeOutboxStore, hold func()) *ThreadManagementService {
	return &ThreadManagementService{
		logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		tagHooks: &fakeTagHooks{},
		uow:      recordingOutboxUoW{UnitOfWork: f.uow, outbox: outbox, hold: hold},
	}
}

func (f *closeIT) complete(ctx context.Context, svc *ThreadManagementService, member uuid.UUID) error {
	return svc.CompleteBotControl(ctx, &dto.CompleteBotControlRequest{
		ThreadID: f.threadID,
		MemberID: member,
		DomainID: itConversationDomainID,
	})
}

// customerWrites saves a customer text message and returns its conversation.
func (f *closeIT) customerWrites(ctx context.Context, outbox *fakeOutboxStore, hold func()) (*uuid.UUID, error) {
	var conv *uuid.UUID

	uow := recordingOutboxUoW{UnitOfWork: f.uow, outbox: outbox, hold: hold}

	err := uow.WithinTransaction(ctx, func(ctx context.Context, tx store.UnitOfWork) error {
		saved, err := saveInConversation(ctx, tx, &model.Message{
			ThreadID: f.threadID,
			DomainID: itConversationDomainID,
			From:     shared.Peer{ID: f.customer, Type: shared.PeerContact},
			Member:   &model.ThreadDialog{BaseModel: shared.BaseModel{ID: f.customerDialog}},
			Type:     model.MessageTypeText,
			Body:     "synthetic",
			Metadata: map[string]any{},
		}, tx.Messages().SaveMessage, nil)
		if err != nil {
			return err
		}

		conv = saved.ConversationID

		return nil
	})

	return conv, err
}

// closeReason returns why conv was closed; nil while it is open.
func (f *closeIT) closeReason(t *testing.T, conv uuid.UUID) *string {
	t.Helper()

	var reason *string
	require.NoError(t, f.pool.QueryRow(t.Context(), `select close_reason from im_thread.conversation where id = $1`, conv).Scan(&reason))

	return reason
}

// requireWaitingForLock waits until one of the pool's sessions is blocked on
// a lock.
func (f *closeIT) requireWaitingForLock(t *testing.T, msg string) {
	t.Helper()

	require.Eventually(t, func() bool {
		var waiting int
		if err := f.pool.QueryRow(t.Context(), `
			select count(*) from pg_stat_activity
			where application_name = $1 and wait_event_type = 'Lock'`, f.app).Scan(&waiting); err != nil {
			return false
		}

		return waiting > 0
	}, 5*time.Second, 20*time.Millisecond, msg)
}

func closedReasons(outboxes ...*fakeOutboxStore) []string {
	var reasons []string

	for _, outbox := range outboxes {
		for _, p := range outbox.published {
			if e, ok := p.event.(*event.ConversationClosed); ok {
				reasons = append(reasons, e.Reason)
			}
		}
	}

	return reasons
}

func TestCompleteBotControl_Conversation_Integration(t *testing.T) {
	f := newCloseIT(t)
	ctx := t.Context()
	outbox := &fakeOutboxStore{}
	svc := f.threads(outbox, nil)

	// A transient bot took control from the owner bot.
	transient := uuid.New()
	f.exec(t, `insert into im_thread.thread_dialog (id, domain_id, thread_id, member_id, thread_role, is_bot, auto_leave) values ($1, $2, $3, $4, $5, true, true)`,
		transient, itConversationDomainID, f.threadID, uuid.New(), int(model.RoleMember))
	f.exec(t, `insert into im_thread.bot_control_stack (thread_id, member_id, position) values ($1, $2, 1)`, f.threadID, transient)
	f.exec(t, `update im_thread.thread set bot_controller_id = $1 where id = $2`, transient, f.threadID)

	first, err := f.customerWrites(ctx, outbox, nil)
	require.NoError(t, err)
	require.NotNil(t, first)

	require.NoError(t, f.complete(ctx, svc, f.botDialog))
	assert.Nil(t, f.closeReason(t, *first), "the transient bot holds the conversation")

	require.NoError(t, f.complete(ctx, svc, transient))
	assert.Nil(t, f.closeReason(t, *first), "the owner schema the transient bot paused resumes in the conversation")

	require.NoError(t, f.complete(ctx, svc, f.botDialog))
	assert.Equal(t, ptr(string(model.ConversationCloseReasonFlowEnd)), f.closeReason(t, *first), "the resumed owner schema's end closes it")

	second, err := f.customerWrites(ctx, outbox, nil)
	require.NoError(t, err)
	require.NotNil(t, second)
	assert.NotEqual(t, *first, *second, "the customer's next message opens a new conversation")

	require.NoError(t, svc.CompleteBotControl(ctx, &dto.CompleteBotControlRequest{
		ThreadID: f.threadID,
		MemberID: f.botDialog,
		DomainID: itConversationDomainID + 1,
	}), "a completion from another domain is ignored")
	assert.Nil(t, f.closeReason(t, *second), "and closes nothing")

	require.NoError(t, f.complete(ctx, svc, f.botDialog))
	require.NoError(t, f.complete(ctx, svc, f.botDialog))
	assert.Equal(t, ptr(string(model.ConversationCloseReasonFlowEnd)), f.closeReason(t, *second))

	assert.Equal(t, []string{string(model.ConversationCloseReasonFlowEnd), string(model.ConversationCloseReasonFlowEnd)},
		closedReasons(outbox), "a repeated completion closes nothing")

	require.NoError(t, svc.CompleteBotControl(ctx, &dto.CompleteBotControlRequest{
		ThreadID: uuid.New(),
		MemberID: f.botDialog,
		DomainID: itConversationDomainID,
	}), "a completion for a thread that is gone is ignored")
}

// An agent who handed the thread back to the bot no longer holds the
// conversation: the owner schema resumes and its end closes it, although the
// agent is removed from the thread only afterwards.
func TestCompleteBotControl_AfterHandBack_Integration(t *testing.T) {
	f := newCloseIT(t)
	ctx := t.Context()
	outbox := &fakeOutboxStore{}
	svc := f.threads(outbox, nil)

	conv, err := f.customerWrites(ctx, outbox, nil)
	require.NoError(t, err)
	require.NotNil(t, conv)

	agent := uuid.New()
	_, err = svc.AddMember(ctx, &dto.AddMemberRequest{
		ThreadID:           f.threadID,
		NewMemberContactID: agent,
		NewMemberRole:      model.RoleMember,
		DomainID:           itConversationDomainID,
		SystemCall:         true,
	})
	require.NoError(t, err)

	require.NoError(t, f.complete(ctx, svc, f.botDialog))
	require.Nil(t, f.closeReason(t, *conv), "the agent leading the chat holds the conversation")

	require.NoError(t, svc.HandBackToBot(ctx, &dto.HandBackToBotRequest{
		ThreadID:           f.threadID,
		InitiatorContactID: agent,
		DomainID:           itConversationDomainID,
	}))

	require.NoError(t, f.complete(ctx, svc, f.botDialog))
	assert.Equal(t, ptr(string(model.ConversationCloseReasonFlowEnd)), f.closeReason(t, *conv))
}

func TestCloseCommand_CustomerEndsConversation_Integration(t *testing.T) {
	f := newCloseIT(t)
	ctx := t.Context()
	joined, closed := &fakeOutboxStore{}, &fakeOutboxStore{}

	conv, err := f.customerWrites(ctx, joined, nil)
	require.NoError(t, err)
	require.NotNil(t, conv)

	// An agent takes the thread over: the owner bot waits on the stack.
	agent := uuid.New()
	agentDialog, err := f.threads(joined, nil).AddMember(ctx, &dto.AddMemberRequest{
		ThreadID:           f.threadID,
		NewMemberContactID: agent,
		NewMemberRole:      model.RoleMember,
		DomainID:           itConversationDomainID,
		SystemCall:         true,
	})
	require.NoError(t, err)

	require.NoError(t, f.complete(ctx, f.threads(joined, nil), f.botDialog))
	require.Nil(t, f.closeReason(t, *conv), "the agent holds the conversation after the owner flow ended")

	from, to := shared.Peer{ID: f.customer, Type: shared.PeerContact}, shared.Peer{ID: f.bot, Type: shared.PeerContact}

	thread, err := f.uow.ThreadStore().ResolveThread(ctx, model.ResolveThreadQuery{From: from, To: to})
	require.NoError(t, err)
	require.NotNil(t, thread)
	require.Nil(t, thread.BotControllerID, "no bot controls the thread the agent took over")

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := f.threads(closed, nil)
	providers := &sentRecorder{}
	messages := &MessageService{
		logger:           logger,
		tagHooks:         &fakeTagHooks{},
		uow:              recordingOutboxUoW{UnitOfWork: f.uow, outbox: closed},
		providersAdapter: providers,
	}

	in := &dto.SendTextRequest{From: from, To: to, Body: model.CommandClose.String(), DomainID: itConversationDomainID, SendID: uuid.NewString()}

	cmd, req, ok := NewCommandDispatcher([]Command{NewCloseCommand(svc, svc, logger)}).Match(thread, in)
	require.True(t, ok, "the customer's /close runs while the agent holds the thread")

	resp, err := messages.runCommand(ctx, in, cmd, req)
	require.NoError(t, err)

	assert.Equal(t, ptr(string(model.ConversationCloseReasonClientLeave)), f.closeReason(t, *conv))
	assert.Equal(t, []string{string(model.ConversationCloseReasonClientLeave)}, closedReasons(closed))

	released := findReleasedEvent(closed)
	require.NotNil(t, released, "the waiting owner bot is told the customer left")
	assert.Equal(t, f.botDialog, released.MemberID)
	assert.Equal(t, string(model.BotControlReasonClientLeave), released.Reason)

	var onStack int
	require.NoError(t, f.pool.QueryRow(ctx, `select count(*) from im_thread.bot_control_stack where thread_id = $1`, f.threadID).Scan(&onStack))
	assert.Zero(t, onStack, "the owner bot left the control stack")

	var leaveReason *string
	require.NoError(t, f.pool.QueryRow(ctx, `select leave_reason from im_thread.thread_dialog where id = $1 and deleted_at is not null`, agentDialog).Scan(&leaveReason))
	assert.Equal(t, ptr(string(model.ConversationCloseReasonClientLeave)), leaveReason, "the agent left the thread")

	// bot_stopped and the agent's leave message are in the closed conversation.
	rows, err := f.pool.Query(ctx, `
		select s.type, m.id, m.conversation_id
		from im_message.messages m
		join im_message.system_messages s on s.message_id = m.id
		where m.thread_id = $1 and s.type = any($2)`, f.threadID, []string{botStoppedSystemType, memberRemovedSystemMessageType})
	require.NoError(t, err)

	inConversation := map[string]*uuid.UUID{}

	for rows.Next() {
		var (
			typ      string
			id       uuid.UUID
			inClosed *uuid.UUID
		)

		require.NoError(t, rows.Scan(&typ, &id, &inClosed))

		inConversation[typ] = inClosed

		if typ == botStoppedSystemType {
			assert.Equal(t, resp.ID, id)
		}
	}

	require.NoError(t, rows.Err())
	assert.Equal(t, map[string]*uuid.UUID{botStoppedSystemType: conv, memberRemovedSystemMessageType: conv}, inConversation)

	require.Len(t, providers.sent, 1, "the agent's leave message reaches external providers")

	next, err := f.customerWrites(ctx, closed, nil)
	require.NoError(t, err)
	require.NotNil(t, next)
	assert.NotEqual(t, *conv, *next, "the customer's next message opens a new conversation")
}

// With a transient bot over the owner bot, the customer's /close stops both
// and grants control to neither, so no schema starts until the customer
// writes again: while the transient bot controls the thread, and while it
// waits under an agent.
func TestCloseCommand_CustomerStopsEveryBot_Integration(t *testing.T) {
	for _, underAgent := range []bool{false, true} {
		name := "transient bot in control"
		if underAgent {
			name = "transient bot waiting under an agent"
		}

		t.Run(name, func(t *testing.T) {
			f := newCloseIT(t)
			ctx := t.Context()
			setup, closed := &fakeOutboxStore{}, &fakeOutboxStore{}

			transient := uuid.New()
			f.exec(t, `insert into im_thread.thread_dialog (id, domain_id, thread_id, member_id, thread_role, is_bot, auto_leave) values ($1, $2, $3, $4, $5, true, true)`,
				transient, itConversationDomainID, f.threadID, uuid.New(), int(model.RoleMember))
			f.exec(t, `insert into im_thread.bot_control_stack (thread_id, member_id, position) values ($1, $2, 1)`, f.threadID, transient)
			f.exec(t, `update im_thread.thread set bot_controller_id = $1 where id = $2`, transient, f.threadID)

			conv, err := f.customerWrites(ctx, setup, nil)
			require.NoError(t, err)
			require.NotNil(t, conv)

			if underAgent {
				_, err = f.threads(setup, nil).AddMember(ctx, &dto.AddMemberRequest{
					ThreadID:           f.threadID,
					NewMemberContactID: uuid.New(),
					NewMemberRole:      model.RoleMember,
					DomainID:           itConversationDomainID,
					SystemCall:         true,
				})
				require.NoError(t, err)
			}

			from, to := shared.Peer{ID: f.customer, Type: shared.PeerContact}, shared.Peer{ID: f.bot, Type: shared.PeerContact}

			thread, err := f.uow.ThreadStore().ResolveThread(ctx, model.ResolveThreadQuery{From: from, To: to})
			require.NoError(t, err)
			require.NotNil(t, thread)
			require.Equal(t, underAgent, thread.BotControllerID == nil)

			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			svc := f.threads(closed, nil)
			messages := &MessageService{
				logger:           logger,
				tagHooks:         &fakeTagHooks{},
				uow:              recordingOutboxUoW{UnitOfWork: f.uow, outbox: closed},
				providersAdapter: &sentRecorder{},
			}

			in := &dto.SendTextRequest{From: from, To: to, Body: model.CommandClose.String(), DomainID: itConversationDomainID, SendID: uuid.NewString()}

			cmd, req, ok := NewCommandDispatcher([]Command{NewCloseCommand(svc, svc, logger)}).Match(thread, in)
			require.True(t, ok)

			_, err = messages.runCommand(ctx, in, cmd, req)
			require.NoError(t, err)

			assert.Equal(t, ptr(string(model.ConversationCloseReasonClientLeave)), f.closeReason(t, *conv))
			assert.Nil(t, findGrantedEvent(closed), "no bot takes the thread over")

			var released []uuid.UUID

			for _, p := range closed.published {
				if e, ok := p.event.(*event.BotControlReleased); ok {
					assert.Equal(t, string(model.BotControlReasonClientLeave), e.Reason)
					released = append(released, e.MemberID)
				}
			}

			assert.Equal(t, []uuid.UUID{transient, f.botDialog}, released, "both bots are told the customer left, top first")

			var (
				onStack    int
				controller *uuid.UUID
			)

			require.NoError(t, f.pool.QueryRow(ctx, `select count(*) from im_thread.bot_control_stack where thread_id = $1`, f.threadID).Scan(&onStack))
			require.NoError(t, f.pool.QueryRow(ctx, `select bot_controller_id from im_thread.thread where id = $1`, f.threadID).Scan(&controller))
			assert.Zero(t, onStack)
			assert.Nil(t, controller)
		})
	}
}

type failingAgentRemover struct{}

func (failingAgentRemover) RemoveAgents(context.Context, store.UnitOfWork, *dto.RemoveAgentsRequest) ([]*model.Message, error) {
	return nil, errors.New("synthetic failure")
}

// A /close that fails part way changes nothing: the bot keeps control, the
// conversation stays open and no bot_stopped is saved.
func TestCloseCommand_FailureRollsBack_Integration(t *testing.T) {
	f := newCloseIT(t)
	ctx := t.Context()
	outbox := &fakeOutboxStore{}

	conv, err := f.customerWrites(ctx, outbox, nil)
	require.NoError(t, err)
	require.NotNil(t, conv)

	from, to := shared.Peer{ID: f.customer, Type: shared.PeerContact}, shared.Peer{ID: f.bot, Type: shared.PeerContact}

	thread, err := f.uow.ThreadStore().ResolveThread(ctx, model.ResolveThreadQuery{From: from, To: to})
	require.NoError(t, err)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	messages := &MessageService{logger: logger, tagHooks: &fakeTagHooks{}, uow: f.uow, providersAdapter: &sentRecorder{}}
	in := &dto.SendTextRequest{From: from, To: to, Body: model.CommandClose.String(), DomainID: itConversationDomainID, SendID: uuid.NewString()}

	cmd, req, ok := NewCommandDispatcher([]Command{NewCloseCommand(f.threads(outbox, nil), failingAgentRemover{}, logger)}).Match(thread, in)
	require.True(t, ok)

	_, err = messages.runCommand(ctx, in, cmd, req)
	require.Error(t, err)

	assert.Nil(t, f.closeReason(t, *conv))

	var (
		onStack, stopped int
		controller       *uuid.UUID
	)

	require.NoError(t, f.pool.QueryRow(ctx, `select count(*) from im_thread.bot_control_stack where thread_id = $1`, f.threadID).Scan(&onStack))
	require.NoError(t, f.pool.QueryRow(ctx, `select bot_controller_id from im_thread.thread where id = $1`, f.threadID).Scan(&controller))
	require.NoError(t, f.pool.QueryRow(ctx, `
		select count(*) from im_message.messages m
		join im_message.system_messages s on s.message_id = m.id
		where m.thread_id = $1 and s.type = $2`, f.threadID, botStoppedSystemType).Scan(&stopped))
	assert.Equal(t, 1, onStack, "the owner bot stays on the stack")
	assert.Equal(t, &f.botDialog, controller, "and in control")
	assert.Zero(t, stopped)
}

// held runs call in a goroutine and returns once its transaction is about to
// commit, still holding its locks; release lets it commit. A failed test
// releases it too, so the cleanup never waits for its locks.
func held(t *testing.T, call func(hold func()) error) (release func(), done <-chan error) {
	t.Helper()

	holding, proceed, finished := make(chan struct{}), make(chan struct{}), make(chan error, 1)

	var once sync.Once

	release = func() { once.Do(func() { close(proceed) }) }
	t.Cleanup(release)

	go func() {
		finished <- call(func() {
			close(holding)
			<-proceed
		})
	}()

	select {
	case <-holding:
	case err := <-finished:
		t.Fatalf("the first call ended before holding its locks: %v", err)
	}

	return release, finished
}

// The owner flow's completion locks the thread, so it sees what a parallel
// call committed and the parallel call sees what it committed.
func TestCompleteBotControl_ThreadLock_Integration(t *testing.T) {
	t.Run("waits for an agent being added", func(t *testing.T) {
		f := newCloseIT(t)
		ctx := t.Context()
		outboxA, outboxB := &fakeOutboxStore{}, &fakeOutboxStore{}

		conv, err := f.customerWrites(ctx, outboxA, nil)
		require.NoError(t, err)
		require.NotNil(t, conv)

		release, added := held(t, func(hold func()) error {
			_, err := f.threads(outboxA, hold).AddMember(ctx, &dto.AddMemberRequest{
				ThreadID:           f.threadID,
				NewMemberContactID: uuid.New(),
				NewMemberRole:      model.RoleMember,
				DomainID:           itConversationDomainID,
				SystemCall:         true,
			})

			return err
		})

		completed := make(chan error, 1)

		go func() { completed <- f.complete(ctx, f.threads(outboxB, nil), f.botDialog) }()

		f.requireWaitingForLock(t, "the completion waits for the thread lock")
		release()

		require.NoError(t, <-added)
		require.NoError(t, <-completed)

		assert.Nil(t, f.closeReason(t, *conv), "the agent added meanwhile holds the conversation")
		assert.Empty(t, closedReasons(outboxA, outboxB))
	})

	t.Run("a customer message waits for it", func(t *testing.T) {
		f := newCloseIT(t)
		ctx := t.Context()
		outboxA, outboxB := &fakeOutboxStore{}, &fakeOutboxStore{}

		conv, err := f.customerWrites(ctx, outboxA, nil)
		require.NoError(t, err)
		require.NotNil(t, conv)

		release, completed := held(t, func(hold func()) error {
			return f.complete(ctx, f.threads(outboxA, hold), f.botDialog)
		})

		type written struct {
			conv *uuid.UUID
			err  error
		}

		wrote := make(chan written, 1)

		go func() {
			next, err := f.customerWrites(ctx, outboxB, nil)
			wrote <- written{next, err}
		}()

		f.requireWaitingForLock(t, "the customer message waits for the thread lock")
		release()

		require.NoError(t, <-completed)

		next := <-wrote
		require.NoError(t, next.err)
		require.NotNil(t, next.conv)

		assert.Equal(t, ptr(string(model.ConversationCloseReasonFlowEnd)), f.closeReason(t, *conv))
		assert.NotEqual(t, *conv, *next.conv, "the message sent meanwhile opens a new conversation")
	})
}
