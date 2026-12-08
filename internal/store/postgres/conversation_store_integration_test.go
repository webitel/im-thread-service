//go:build integration

package postgres

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/store"
	queryobject "github.com/webitel/im-thread-service/internal/store/query_object"
)

// Integration tests for the conversation store against the real im_* schema,
// in one transaction that is always rolled back; all data is synthetic.
//
//	POSTGRES_DSN=postgres://... go test -tags=integration -run Conversation ./internal/store/postgres/ -count=1 -v

func threadConversationID(t *testing.T, tx pgx.Tx, threadID uuid.UUID) *uuid.UUID {
	t.Helper()

	var id *uuid.UUID
	require.NoError(t, tx.QueryRow(context.Background(),
		`select conversation_id from im_thread.thread where id = $1`, threadID).Scan(&id))

	return id
}

func TestConversationStore_Lifecycle_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	ctx := context.Background()
	client := uuid.New()
	th := newITThread(t, tx, client)
	first, _ := th.message(t, model.MessageTypeText, client, nil)
	s := NewConversationStore(tx)

	_, err := s.FindOpen(ctx, th.id, int(itDomainID))
	require.ErrorIs(t, err, store.ErrConversationNotFound, "a new thread has no open conversation")

	_, err = s.FindLatest(ctx, th.id, int(itDomainID))
	require.ErrorIs(t, err, store.ErrConversationNotFound, "a new thread has no conversation at all")

	a, err := s.Open(ctx, &model.Conversation{ThreadID: th.id, DomainID: int(itDomainID), FirstMessageID: first})
	require.NoError(t, err)
	require.NotEqual(t, uuid.Nil, a.ID, "the database generates the id")
	assert.True(t, a.IsOpen())
	assert.Equal(t, first, a.FirstMessageID)
	assert.Equal(t, int(itDomainID), a.DomainID)
	assert.Nil(t, a.FlowEndedAt)
	assert.Equal(t, &a.ID, threadConversationID(t, tx, th.id), "open points the thread at the conversation")

	open, err := s.FindOpen(ctx, th.id, int(itDomainID))
	require.NoError(t, err)
	assert.Equal(t, a.ID, open.ID)

	_, err = s.Open(ctx, &model.Conversation{ThreadID: th.id, DomainID: int(itDomainID), FirstMessageID: first})
	require.ErrorIs(t, err, store.ErrConversationAlreadyOpen, "one open conversation per thread")

	open, err = s.FindOpen(ctx, th.id, int(itDomainID))
	require.NoError(t, err, "a second open leaves the caller's transaction usable")
	assert.Equal(t, a.ID, open.ID)

	closed, err := s.Close(ctx, a.ID, int(itDomainID), model.ConversationCloseFlowEnd)
	require.NoError(t, err)
	assert.True(t, closed)
	assert.Nil(t, threadConversationID(t, tx, th.id), "close detaches the thread")

	closed, err = s.Close(ctx, a.ID, int(itDomainID), model.ConversationCloseClientLeave)
	require.NoError(t, err)
	assert.False(t, closed, "closing twice is a no-op")

	got, err := s.Get(ctx, a.ID, int(itDomainID))
	require.NoError(t, err)
	require.NotNil(t, got.ClosedAt)
	require.NotNil(t, got.CloseReason)
	assert.Equal(t, model.ConversationCloseFlowEnd, *got.CloseReason, "the second close keeps the first reason")

	_, err = s.FindOpen(ctx, th.id, int(itDomainID))
	require.ErrorIs(t, err, store.ErrConversationNotFound, "no open conversation after close")

	// A random (v4) id may sort below a: the newest is still found, because
	// created_at is the insert clock, not the shared transaction start.
	second, _ := th.message(t, model.MessageTypeText, client, nil)
	wantID := uuid.New()
	b, err := s.Open(ctx, &model.Conversation{ID: wantID, ThreadID: th.id, DomainID: int(itDomainID), FirstMessageID: second})
	require.NoError(t, err)
	assert.Equal(t, wantID, b.ID, "a caller-chosen id is kept")
	assert.Equal(t, &b.ID, threadConversationID(t, tx, th.id))
	assert.True(t, b.CreatedAt.After(a.CreatedAt), "opened later in the same transaction, created later")

	latest, err := s.FindLatest(ctx, th.id, int(itDomainID))
	require.NoError(t, err)
	assert.Equal(t, b.ID, latest.ID)

	other := newITThread(t, tx, client)
	otherFirst, _ := other.message(t, model.MessageTypeText, client, nil)
	_, err = s.Open(ctx, &model.Conversation{ID: a.ID, ThreadID: other.id, DomainID: int(itDomainID), FirstMessageID: otherFirst})
	assert.Equal(t, codes.AlreadyExists, errors.Code(err), "a caller-chosen id that is taken")

	_, err = s.FindOpen(ctx, other.id, int(itDomainID))
	require.ErrorIs(t, err, store.ErrConversationNotFound, "a taken id leaves the caller's transaction usable")

	closed, err = s.Close(ctx, a.ID, int(itDomainID), model.ConversationCloseFlowLost)
	require.NoError(t, err)
	assert.False(t, closed)
	assert.Equal(t, &b.ID, threadConversationID(t, tx, th.id), "a late close of an old conversation leaves the new one attached")

	// The thread points elsewhere (another writer moved it): closing b must not
	// clear that pointer.
	elsewhere := uuid.New()
	_, err = tx.Exec(ctx, `update im_thread.thread set conversation_id = $1 where id = $2`, elsewhere, th.id)
	require.NoError(t, err)

	closed, err = s.Close(ctx, b.ID, int(itDomainID), model.ConversationCloseAgentLeave)
	require.NoError(t, err)
	assert.True(t, closed)
	assert.Equal(t, &elsewhere, threadConversationID(t, tx, th.id), "close clears only a pointer at itself")

	got, err = s.Get(ctx, b.ID, int(itDomainID))
	require.NoError(t, err)
	require.NotNil(t, got.ClosedAt)
	assert.False(t, got.ClosedAt.Before(got.CreatedAt), "closed no earlier than created")
}

// Two transactions open a conversation on one thread at the same time: one
// wins, the other gets ErrConversationAlreadyOpen and can go on with its
// transaction. The rows are committed (other connections must see them) and
// deleted at the end.
func TestConversationStore_ConcurrentOpen_Integration(t *testing.T) {
	ctx := context.Background()
	pool := itPool(t)
	client := uuid.New()

	setup, err := pool.Begin(ctx)
	require.NoError(t, err)

	th := newITThread(t, setup, client)
	first, _ := th.message(t, model.MessageTypeText, client, nil)
	require.NoError(t, setup.Commit(ctx))

	t.Cleanup(func() {
		for _, q := range []string{
			`delete from im_message.messages where thread_id = $1`,
			`delete from im_thread.thread_dialog where thread_id = $1`,
			`delete from im_thread.thread where id = $1`,
		} {
			if _, err := pool.Exec(context.Background(), q, th.id); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	})

	open := func(tx pgx.Tx) (*model.Conversation, error) {
		return NewConversationStore(tx).Open(ctx, &model.Conversation{ThreadID: th.id, DomainID: int(itDomainID), FirstMessageID: first})
	}

	winner, err := pool.Begin(ctx)
	require.NoError(t, err)

	defer func() { _ = winner.Rollback(ctx) }()

	won, err := open(winner)
	require.NoError(t, err)

	loser, err := pool.Begin(ctx)
	require.NoError(t, err)

	defer func() { _ = loser.Rollback(ctx) }()

	// The loser blocks on the thread row lock until the winner commits.
	type result struct {
		conv *model.Conversation
		err  error
	}

	done := make(chan result, 1)

	go func() {
		conv, err := open(loser)
		done <- result{conv, err}
	}()

	require.NoError(t, winner.Commit(ctx))

	lost := <-done
	require.ErrorIs(t, lost.err, store.ErrConversationAlreadyOpen)
	assert.Nil(t, lost.conv)

	current, err := NewConversationStore(loser).FindOpen(ctx, th.id, int(itDomainID))
	require.NoError(t, err, "the loser's transaction stays usable")
	assert.Equal(t, won.ID, current.ID)
}

func TestConversationStore_DomainIsolation_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	ctx := context.Background()
	client := uuid.New()
	th := newITThread(t, tx, client)
	first, _ := th.message(t, model.MessageTypeText, client, nil)
	s := NewConversationStore(tx)
	otherDomain := int(itDomainID) - 1

	_, err := s.Open(ctx, &model.Conversation{ThreadID: th.id, DomainID: otherDomain, FirstMessageID: first})
	require.Error(t, err)
	assert.Equal(t, codes.NotFound, errors.Code(err), "a thread of another domain is not found")

	a, err := s.Open(ctx, &model.Conversation{ThreadID: th.id, DomainID: int(itDomainID), FirstMessageID: first})
	require.NoError(t, err)

	_, err = s.Get(ctx, a.ID, otherDomain)
	require.ErrorIs(t, err, store.ErrConversationNotFound)

	_, err = s.FindOpen(ctx, th.id, otherDomain)
	require.ErrorIs(t, err, store.ErrConversationNotFound)

	_, err = s.FindLatest(ctx, th.id, otherDomain)
	require.ErrorIs(t, err, store.ErrConversationNotFound)

	closed, err := s.Close(ctx, a.ID, otherDomain, model.ConversationCloseFlowEnd)
	require.NoError(t, err)
	assert.False(t, closed, "another domain cannot close it")
	assert.Equal(t, &a.ID, threadConversationID(t, tx, th.id))
}

func TestConversationStore_RejectsInvalidInput_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	ctx := context.Background()
	client := uuid.New()
	th := newITThread(t, tx, client)
	first, _ := th.message(t, model.MessageTypeText, client, nil)
	s := NewConversationStore(tx)

	_, err := s.Open(ctx, &model.Conversation{ThreadID: th.id, DomainID: int(itDomainID)})
	assert.Equal(t, codes.InvalidArgument, errors.Code(err), "first message is required")

	_, err = s.Open(ctx, &model.Conversation{ThreadID: uuid.New(), DomainID: int(itDomainID), FirstMessageID: first})
	assert.Equal(t, codes.NotFound, errors.Code(err), "unknown thread")

	other := newITThread(t, tx, client)
	otherMsg, _ := other.message(t, model.MessageTypeText, client, nil)
	_, err = s.Open(ctx, &model.Conversation{ThreadID: th.id, DomainID: int(itDomainID), FirstMessageID: otherMsg})
	assert.Equal(t, codes.NotFound, errors.Code(err), "a message of another thread")

	_, err = s.Open(ctx, &model.Conversation{ThreadID: th.id, DomainID: int(itDomainID), FirstMessageID: uuid.New()})
	assert.Equal(t, codes.NotFound, errors.Code(err), "an unknown message")

	a, err := s.Open(ctx, &model.Conversation{ThreadID: th.id, DomainID: int(itDomainID), FirstMessageID: first})
	require.NoError(t, err)

	closed, err := s.Close(ctx, a.ID, int(itDomainID), model.ConversationCloseReason("timeout"))
	assert.Equal(t, codes.InvalidArgument, errors.Code(err))
	assert.False(t, closed)
}

func TestConversationColumns_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	ctx := context.Background()
	client := uuid.New()
	th := newITThread(t, tx, client)
	msgID, _ := th.message(t, model.MessageTypeText, client, nil)

	a, err := NewConversationStore(tx).Open(ctx, &model.Conversation{ThreadID: th.id, DomainID: int(itDomainID), FirstMessageID: msgID})
	require.NoError(t, err)

	_, err = tx.Exec(ctx, `update im_message.messages set conversation_id = $1 where id = $2`, a.ID, msgID)
	require.NoError(t, err)

	var viewConversation *uuid.UUID
	require.NoError(t, tx.QueryRow(ctx,
		`select conversation_id from im_thread.v_messages where id = $1`, msgID).Scan(&viewConversation))
	assert.Equal(t, &a.ID, viewConversation, "history exposes the message's conversation")

	_, err = tx.Exec(ctx, `insert into im_thread.thread_variables (thread_id, variables, conversation_id) values ($1, '{}'::jsonb, $2)`, th.id, a.ID)
	require.NoError(t, err, "variables carry a conversation")

	thread, err := NewThreadStore(tx).Get(ctx, queryobject.NewThreadQueryObject().WithIDFilter(th.id).WithDomainIDFilter(int(itDomainID)))
	require.NoError(t, err)
	require.NotNil(t, thread.ConversationID)
	assert.Equal(t, a.ID, *thread.ConversationID, "the thread model carries its open conversation")
}
