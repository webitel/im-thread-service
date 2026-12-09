//go:build integration

package service

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/webitel/im-thread-service/internal/domain/event"
	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/domain/shared"
	"github.com/webitel/im-thread-service/internal/store"
	"github.com/webitel/im-thread-service/internal/store/postgres"
)

// Two customer messages written at the same time open one conversation, on a
// real Postgres. The rows are committed (each transaction must see the
// other's) and deleted at the end; all data is synthetic and outbox events are
// recorded in memory instead of being written for the relay.
//
//	POSTGRES_DSN=postgres://... go test -tags=integration -run ConcurrentCustomerMessages ./internal/service/ -count=1 -v

const itConversationDomainID = 2147480002

// recordingOutboxUoW is the real unit of work with the outbox kept in memory.
// hold, when set, runs before a transaction commits, while it still holds its
// locks.
type recordingOutboxUoW struct {
	store.UnitOfWork

	outbox *fakeOutboxStore
	hold   func()
}

func (u recordingOutboxUoW) Outbox() store.OutboxStore { return u.outbox }

func (u recordingOutboxUoW) WithinTransaction(ctx context.Context, fn func(context.Context, store.UnitOfWork) error) error {
	return u.UnitOfWork.WithinTransaction(ctx, func(ctx context.Context, tx store.UnitOfWork) error {
		if err := fn(ctx, recordingOutboxUoW{UnitOfWork: tx, outbox: u.outbox}); err != nil {
			return err
		}

		if u.hold != nil {
			u.hold()
		}

		return nil
	})
}

func TestSaveInConversation_ConcurrentCustomerMessages_Integration(t *testing.T) {
	dsn := os.Getenv("POSTGRES_DSN")
	if dsn == "" {
		t.Skip("POSTGRES_DSN not set")
	}

	ctx := t.Context()

	pool, err := pgxpool.New(ctx, dsn)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	threadID, customer, bot := uuid.New(), uuid.New(), uuid.New()
	customerDialog, botDialog := uuid.New(), uuid.New()

	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`insert into im_thread.thread (id, domain_id, kind) values ($1, $2, 0)`, []any{threadID, itConversationDomainID}},
		// The customer and the bot founded the thread. The customer carries no
		// provider gate, like an application client.
		{`insert into im_thread.thread_dialog (id, domain_id, thread_id, member_id, thread_role) values ($1, $2, $3, $4, $5)`, []any{customerDialog, itConversationDomainID, threadID, customer, int(model.RoleOwner)}},
		{`insert into im_thread.thread_dialog (id, domain_id, thread_id, member_id, thread_role, is_bot) values ($1, $2, $3, $4, $5, true)`, []any{botDialog, itConversationDomainID, threadID, bot, int(model.RoleOwner)}},
		{`update im_thread.thread set owner_bot_id = $1 where id = $2`, []any{botDialog, threadID}},
	} {
		_, err = pool.Exec(ctx, q.sql, q.args...)
		require.NoError(t, err)
	}

	t.Cleanup(func() {
		for _, q := range []string{
			`update im_thread.thread set owner_bot_id = null where id = $1`,
			`delete from im_message.messages where thread_id = $1`,
			`delete from im_thread.conversation where thread_id = $1`,
			`delete from im_thread.thread_dialog where thread_id = $1`,
			`delete from im_thread.thread where id = $1`,
		} {
			if _, err := pool.Exec(context.Background(), q, threadID); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	})

	uow := postgres.NewPgxUnitOfWork(pool, watermill.NopLogger{})

	send := func(outbox *fakeOutboxStore, hold func()) (*model.Message, error) {
		var saved *model.Message

		err := uow.WithinTransaction(ctx, func(ctx context.Context, tx store.UnitOfWork) error {
			msg := &model.Message{
				ThreadID: threadID,
				DomainID: itConversationDomainID,
				From:     shared.Peer{ID: customer, Type: shared.PeerContact},
				Member:   &model.ThreadDialog{BaseModel: shared.BaseModel{ID: customerDialog}},
				Type:     model.MessageTypeText,
				Body:     "synthetic",
				Metadata: map[string]any{},
			}

			var err error
			if saved, err = saveInConversation(ctx, recordingOutboxUoW{UnitOfWork: tx, outbox: outbox}, msg, tx.Messages().SaveMessage, nil); err != nil {
				return err
			}

			hold()

			return nil
		})

		return saved, err
	}

	outboxA, outboxB := &fakeOutboxStore{}, &fakeOutboxStore{}
	savedA, release := make(chan struct{}), make(chan struct{})

	// A failed assertion must not leave A holding the thread lock: cleanup
	// deletes the thread and would wait for it.
	var releaseOnce sync.Once
	releaseA := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseA)

	type result struct {
		msg *model.Message
		err error
	}

	doneA, doneB := make(chan result, 1), make(chan result, 1)

	go func() {
		msg, err := send(outboxA, func() {
			close(savedA)
			<-release
		})
		doneA <- result{msg, err}
	}()

	select {
	case <-savedA:
	case a := <-doneA:
		t.Fatalf("the first message failed before holding the lock: %v", a.err)
	}

	go func() {
		msg, err := send(outboxB, func() {})
		doneB <- result{msg, err}
	}()

	// B must be waiting on the thread lock A holds before A commits.
	require.Eventually(t, func() bool {
		var waiting int
		if err := pool.QueryRow(ctx, `
			select count(*) from pg_stat_activity
			where datname = current_database() and pid <> pg_backend_pid()
				and wait_event_type = 'Lock' and query like '%owner_bot_role%'`).Scan(&waiting); err != nil {
			return false
		}

		return waiting > 0
	}, 5*time.Second, 20*time.Millisecond, "the second message waits for the thread lock")

	releaseA()

	a, b := <-doneA, <-doneB
	require.NoError(t, a.err)
	require.NoError(t, b.err)
	require.NotNil(t, a.msg.ConversationID)
	require.NotNil(t, b.msg.ConversationID)
	assert.Equal(t, *a.msg.ConversationID, *b.msg.ConversationID, "both messages are in one conversation")

	var conversations int
	require.NoError(t, pool.QueryRow(ctx, `select count(*) from im_thread.conversation where thread_id = $1`, threadID).Scan(&conversations))
	assert.Equal(t, 1, conversations, "one conversation is opened")

	conv, err := postgres.NewConversationStore(pool).FindOpen(ctx, threadID, itConversationDomainID)
	require.NoError(t, err)
	assert.Equal(t, *a.msg.ConversationID, conv.ID)

	opened := 0

	for _, p := range append(outboxA.published, outboxB.published...) {
		if _, ok := p.event.(*event.ConversationOpened); ok {
			opened++
		}
	}

	assert.Equal(t, 1, opened, "conversation.opened is published once")
}
