//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/store"
)

// Runs in one transaction that is always rolled back.

func TestConversationStore_Lifecycle_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	ctx := t.Context()
	th := newITThread(t, tx, uuid.New())
	s := NewConversationStore(tx)
	domainID := int(itDomainID)

	_, err := s.FindOpen(ctx, th.id, domainID)
	require.ErrorIs(t, err, store.ErrConversationNotFound, "a new thread has no open conversation")

	a, err := s.Open(ctx, &model.Conversation{ThreadID: th.id, DomainID: domainID})
	require.NoError(t, err)
	require.NotEqual(t, uuid.Nil, a.ID, "the database generates the id")
	assert.True(t, a.IsOpen())
	assert.Equal(t, domainID, a.DomainID)

	open, err := s.FindOpen(ctx, th.id, domainID)
	require.NoError(t, err)
	assert.Equal(t, a.ID, open.ID)

	closed, err := s.Close(ctx, a.ID, domainID, model.ConversationCloseReasonFlowEnd)
	require.NoError(t, err)
	require.NotNil(t, closed)
	require.NotNil(t, closed.ClosedAt)
	assert.Equal(t, model.ConversationCloseReasonFlowEnd, *closed.CloseReason)

	_, err = s.Close(ctx, a.ID, domainID, model.ConversationCloseReasonClientLeave)
	require.ErrorIs(t, err, store.ErrConversationNotFound, "closing twice is a no-op")

	got, err := s.Get(ctx, a.ID, domainID)
	require.NoError(t, err)
	assert.Equal(t, model.ConversationCloseReasonFlowEnd, *got.CloseReason, "the second close keeps the first reason")

	_, err = s.FindOpen(ctx, th.id, domainID)
	require.ErrorIs(t, err, store.ErrConversationNotFound, "no open conversation after close")

	wantID := uuid.New()
	b, err := s.Open(ctx, &model.Conversation{ID: wantID, ThreadID: th.id, DomainID: domainID})
	require.NoError(t, err)
	assert.Equal(t, wantID, b.ID, "a caller-chosen id is kept")
}

func TestConversationStore_OneOpenPerThread_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	ctx := t.Context()
	th := newITThread(t, tx, uuid.New())
	s := NewConversationStore(tx)

	_, err := s.Open(ctx, &model.Conversation{ThreadID: th.id, DomainID: int(itDomainID)})
	require.NoError(t, err)

	_, err = s.Open(ctx, &model.Conversation{ThreadID: th.id, DomainID: int(itDomainID)})
	require.Error(t, err, "the database refuses a second open conversation")
}

func TestConversationStore_DomainIsolation_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	ctx := t.Context()
	th := newITThread(t, tx, uuid.New())
	s := NewConversationStore(tx)
	otherDomain := int(itDomainID) - 1

	a, err := s.Open(ctx, &model.Conversation{ThreadID: th.id, DomainID: int(itDomainID)})
	require.NoError(t, err)

	_, err = s.Get(ctx, a.ID, otherDomain)
	require.ErrorIs(t, err, store.ErrConversationNotFound)

	_, err = s.FindOpen(ctx, th.id, otherDomain)
	require.ErrorIs(t, err, store.ErrConversationNotFound)

	_, err = s.Close(ctx, a.ID, otherDomain, model.ConversationCloseReasonFlowEnd)
	require.ErrorIs(t, err, store.ErrConversationNotFound, "another domain cannot close it")
}

func TestConversationColumns_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	ctx := t.Context()
	client := uuid.New()
	th := newITThread(t, tx, client)
	msgID, _ := th.message(t, model.MessageTypeText, client, nil)

	a, err := NewConversationStore(tx).Open(ctx, &model.Conversation{ThreadID: th.id, DomainID: int(itDomainID)})
	require.NoError(t, err)

	_, err = tx.Exec(ctx, `update im_message.messages set conversation_id = $1 where id = $2`, a.ID, msgID)
	require.NoError(t, err)

	var viewConversation *uuid.UUID
	require.NoError(t, tx.QueryRow(ctx,
		`select conversation_id from im_thread.v_messages where id = $1`, msgID).Scan(&viewConversation))
	assert.Equal(t, &a.ID, viewConversation, "history exposes the message's conversation")

	_, err = tx.Exec(ctx, `insert into im_thread.thread_variables (thread_id, variables, conversation_id) values ($1, '{}'::jsonb, $2)`, th.id, a.ID)
	require.NoError(t, err, "variables carry a conversation")
}

type beginFixture struct {
	ctx      context.Context
	tx       pgx.Tx
	th       *itThread
	s        *conversationStore
	client   uuid.UUID
	owner    uuid.UUID
	temp     uuid.UUID
	domainID int64
}

func (f *beginFixture) newDialog(t *testing.T, isBot bool) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := f.tx.Exec(f.ctx, `
		insert into im_thread.thread_dialog (id, thread_id, domain_id, is_bot, member_id)
		values ($1, $2, $3, $4, $5)`,
		id, f.th.id, f.domainID, isBot, uuid.New())
	require.NoError(t, err)
	return id
}

func newBeginFixture(t *testing.T) *beginFixture {
	t.Helper()

	tx := rolledBackTx(t)
	client := uuid.New()
	th := newITThread(t, tx, client)

	f := &beginFixture{
		ctx: t.Context(), tx: tx, th: th, client: client,
		domainID: int64(itDomainID),
		s:        NewConversationStore(tx),
	}

	f.owner = f.newDialog(t, true)
	f.temp = f.newDialog(t, true)

	_, err := tx.Exec(f.ctx, `update im_thread.thread set owner_bot_id = $1 where id = $2`, f.owner, th.id)
	require.NoError(t, err)

	return f
}

func (f *beginFixture) begin(member, start uuid.UUID) (uuid.UUID, error) {
	conv, err := f.s.BeginConversation(f.ctx, f.th.id, member, start, f.domainID)
	if err != nil {
		return uuid.Nil, err
	}

	return conv.ID, nil
	// return f.s.BeginConversation(f.ctx, f.th.id, member, start, f.domainID)
}

func (f *beginFixture) openConv(t *testing.T) uuid.UUID {
	t.Helper()
	c, err := f.s.Open(f.ctx, &model.Conversation{ThreadID: f.th.id, DomainID: int(f.domainID)})
	require.NoError(t, err)
	return c.ID
}

func (f *beginFixture) closeConv(t *testing.T, id uuid.UUID) {
	t.Helper()
	_, err := f.s.Close(f.ctx, id, int(f.domainID), model.ConversationCloseReasonFlowEnd)
	require.NoError(t, err)
}

func (f *beginFixture) msgs(t *testing.T, conv uuid.UUID, n int) []uuid.UUID {
	t.Helper()
	ids := make([]uuid.UUID, n)
	for i := range ids {
		id, _ := f.th.message(t, model.MessageTypeText, f.client, nil)
		time.Sleep(2 * time.Millisecond)
		_, err := f.tx.Exec(f.ctx, `update im_message.messages set conversation_id = $1 where id = $2`, conv, id)
		require.NoError(t, err)
		ids[i] = id
	}
	return ids
}

func (f *beginFixture) botMsg(t *testing.T, conv uuid.UUID) uuid.UUID {
	t.Helper()
	id, _ := f.th.message(t, model.MessageTypeText, f.owner, nil)
	time.Sleep(2 * time.Millisecond)
	_, err := f.tx.Exec(f.ctx, `update im_message.messages set conversation_id = $1 where id = $2`, conv, id)
	require.NoError(t, err)
	return id
}

func (f *beginFixture) convOf(t *testing.T, msg uuid.UUID) uuid.UUID {
	t.Helper()
	var c uuid.UUID
	require.NoError(t, f.tx.QueryRow(f.ctx,
		`select conversation_id from im_message.messages where id = $1`, msg).Scan(&c))
	return c
}

func (f *beginFixture) closedAt(t *testing.T, conv uuid.UUID) bool {
	t.Helper()
	var closed bool
	require.NoError(t, f.tx.QueryRow(f.ctx,
		`select closed_at is not null from im_thread.conversation where id = $1`, conv).Scan(&closed))
	return closed
}

func (f *beginFixture) openCount(t *testing.T) int {
	t.Helper()
	var n int
	require.NoError(t, f.tx.QueryRow(f.ctx,
		`select count(*) from im_thread.conversation where thread_id = $1 and closed_at is null`,
		f.th.id).Scan(&n))
	return n
}

func TestBeginConversation_SplitsOpenConversation_Integration(t *testing.T) {
	f := newBeginFixture(t)
	old := f.openConv(t)
	m := f.msgs(t, old, 4)

	got, err := f.begin(f.owner, m[2])
	require.NoError(t, err)

	assert.NotEqual(t, old, got, "a new conversation is started")
	assert.Equal(t, old, f.convOf(t, m[0]), "earlier messages stay")
	assert.Equal(t, old, f.convOf(t, m[1]))
	assert.Equal(t, got, f.convOf(t, m[2]), "the start message moves")
	assert.Equal(t, got, f.convOf(t, m[3]), "later messages move")
	assert.True(t, f.closedAt(t, old), "the old conversation is closed")
	assert.False(t, f.closedAt(t, got))
	assert.Equal(t, 1, f.openCount(t))
}

func TestBeginConversation_SplitsAlreadyClosedConversation_Integration(t *testing.T) {
	f := newBeginFixture(t)
	old := f.openConv(t)
	m := f.msgs(t, old, 3)
	f.closeConv(t, old)

	got, err := f.begin(f.owner, m[2])
	require.NoError(t, err)

	assert.NotEqual(t, old, got)
	assert.Equal(t, old, f.convOf(t, m[1]))
	assert.Equal(t, got, f.convOf(t, m[2]))
	assert.True(t, f.closedAt(t, old))
	assert.Equal(t, 1, f.openCount(t))
}

func TestBeginConversation_Idempotent_Integration(t *testing.T) {
	f := newBeginFixture(t)
	old := f.openConv(t)
	m := f.msgs(t, old, 3)

	first, err := f.begin(f.owner, m[1])
	require.NoError(t, err)

	for range 3 {
		again, err := f.begin(f.owner, m[1])
		require.NoError(t, err)
		assert.Equal(t, first, again, "a repeated call returns the same conversation")
	}

	assert.Equal(t, 1, f.openCount(t), "no extra conversations are created")
	assert.Equal(t, first, f.convOf(t, m[1]))
	assert.Equal(t, first, f.convOf(t, m[2]))
}

func TestBeginConversation_StartIsFirstInConversation_Integration(t *testing.T) {
	f := newBeginFixture(t)
	conv := f.openConv(t)
	m := f.msgs(t, conv, 2)

	got, err := f.begin(f.owner, m[0])
	require.NoError(t, err)

	assert.Equal(t, conv, got)
	assert.Equal(t, conv, f.convOf(t, m[1]))
	assert.False(t, f.closedAt(t, conv))
}

func TestBeginConversation_TemporaryBotGetsCurrent_Integration(t *testing.T) {
	f := newBeginFixture(t)
	conv := f.openConv(t)
	m := f.msgs(t, conv, 3)

	got, err := f.begin(f.temp, m[1])
	require.NoError(t, err)

	assert.Equal(t, conv, got)
	assert.Equal(t, conv, f.convOf(t, m[1]))
	assert.Equal(t, 1, f.openCount(t))
}

func TestBeginConversation_TemporaryBotNoOpenConversation_Integration(t *testing.T) {
	f := newBeginFixture(t)

	_, err := f.begin(f.temp, uuid.Nil)
	require.ErrorIs(t, err, store.ErrConversationBeginNil)
	assert.Equal(t, 0, f.openCount(t), "a temporary bot never opens a conversation")
}

func TestBeginConversation_BotStartReturnsCurrent_Integration(t *testing.T) {
	f := newBeginFixture(t)
	conv := f.openConv(t)
	f.msgs(t, conv, 1)
	botMsg := f.botMsg(t, conv)
	f.msgs(t, conv, 1)

	got, err := f.begin(f.owner, botMsg)
	require.NoError(t, err)

	assert.Equal(t, conv, got)
	assert.Equal(t, conv, f.convOf(t, botMsg), "nothing is moved")
	assert.False(t, f.closedAt(t, conv))
	assert.Equal(t, 1, f.openCount(t))
}

func TestBeginConversation_NoStartReturnsCurrent_Integration(t *testing.T) {
	f := newBeginFixture(t)
	conv := f.openConv(t)

	got, err := f.begin(f.owner, uuid.Nil)
	require.NoError(t, err)

	assert.Equal(t, conv, got)
	assert.Equal(t, 1, f.openCount(t))
}

func TestBeginConversation_NoStartNoOpen_OpensNew_Integration(t *testing.T) {
	f := newBeginFixture(t)
	closed := f.openConv(t)
	f.closeConv(t, closed)

	got, err := f.begin(f.owner, uuid.Nil)
	require.NoError(t, err)

	assert.NotEqual(t, uuid.Nil, got)
	assert.NotEqual(t, closed, got)
	assert.Equal(t, 1, f.openCount(t))

	again, err := f.begin(f.owner, uuid.Nil)
	require.NoError(t, err)
	assert.Equal(t, got, again, "the second call reuses the new open conversation")
}

func TestBeginConversation_BotStartNoOpen_OpensNew_Integration(t *testing.T) {
	f := newBeginFixture(t)
	closed := f.openConv(t)
	botMsg := f.botMsg(t, closed)
	f.closeConv(t, closed)

	got, err := f.begin(f.owner, botMsg)
	require.NoError(t, err)

	assert.NotEqual(t, closed, got)
	assert.Equal(t, 1, f.openCount(t))
	assert.Equal(t, closed, f.convOf(t, botMsg), "the bot message is not moved")
}

func TestBeginConversation_UnknownThreadOrDomain_Integration(t *testing.T) {
	f := newBeginFixture(t)
	f.openConv(t)

	_, err := f.s.BeginConversation(f.ctx, uuid.New(), f.owner, uuid.Nil, f.domainID)
	require.ErrorIs(t, err, store.ErrConversationBeginNil, "unknown thread")

	_, err = f.s.BeginConversation(f.ctx, f.th.id, f.owner, uuid.Nil, f.domainID-1)
	require.ErrorIs(t, err, store.ErrConversationBeginNil, "another domain")
}

func TestConversationStore_List_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	ctx := t.Context()
	th := newITThread(t, tx, uuid.New())
	other := newITThread(t, tx, uuid.New())
	s := NewConversationStore(tx)
	domainID := int(itDomainID)

	ids := make([]uuid.UUID, 0, 3)
	for range 3 {
		c, err := s.Open(ctx, &model.Conversation{ThreadID: th.id, DomainID: domainID})
		require.NoError(t, err)

		_, err = s.Close(ctx, c.ID, domainID, model.ConversationCloseReasonFlowEnd)
		require.NoError(t, err)

		ids = append(ids, c.ID)
	}

	_, err := s.Open(ctx, &model.Conversation{ThreadID: other.id, DomainID: domainID})
	require.NoError(t, err)

	listIDs := func(convs []*model.Conversation) []uuid.UUID {
		out := make([]uuid.UUID, 0, len(convs))
		for _, c := range convs {
			out = append(out, c.ID)
		}

		return out
	}

	all, err := s.List(ctx, th.id, domainID, 0, 10)
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{ids[2], ids[1], ids[0]}, listIDs(all), "newest first, other threads excluded")
	require.NotNil(t, all[0].CloseReason)
	assert.Equal(t, model.ConversationCloseReasonFlowEnd, *all[0].CloseReason)
	assert.NotNil(t, all[0].ClosedAt)

	page, err := s.List(ctx, th.id, domainID, 1, 1)
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{ids[1]}, listIDs(page))

	anyDomain, err := s.List(ctx, th.id, 0, 0, 10)
	require.NoError(t, err)
	assert.Len(t, anyDomain, 3, "domain 0 does not filter")

	otherDomain, err := s.List(ctx, th.id, domainID+1, 0, 10)
	require.NoError(t, err)
	assert.Empty(t, otherDomain)
}

func TestConversationStore_FlowEnded_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	ctx := t.Context()
	th := newITThread(t, tx, uuid.New())
	s := NewConversationStore(tx)
	domainID := int(itDomainID)

	conv, err := s.Open(ctx, &model.Conversation{ThreadID: th.id, DomainID: domainID})
	require.NoError(t, err)
	assert.Nil(t, conv.FlowEndedAt)

	require.NoError(t, s.MarkFlowEnded(ctx, conv.ID, domainID-1))
	open, err := s.FindOpen(ctx, th.id, domainID)
	require.NoError(t, err)
	assert.Nil(t, open.FlowEndedAt, "another domain cannot mark it")

	require.NoError(t, s.MarkFlowEnded(ctx, conv.ID, domainID))
	open, err = s.FindOpen(ctx, th.id, domainID)
	require.NoError(t, err)
	require.NotNil(t, open.FlowEndedAt)

	require.NoError(t, s.MarkFlowEnded(ctx, conv.ID, domainID))
	again, err := s.FindOpen(ctx, th.id, domainID)
	require.NoError(t, err)
	assert.Equal(t, open.FlowEndedAt, again.FlowEndedAt, "marking again keeps when the flow ended")

	require.NoError(t, s.ClearFlowEnded(ctx, th.id, domainID-1))
	again, err = s.FindOpen(ctx, th.id, domainID)
	require.NoError(t, err)
	assert.NotNil(t, again.FlowEndedAt, "another domain cannot clear it")

	require.NoError(t, s.ClearFlowEnded(ctx, th.id, domainID))
	again, err = s.FindOpen(ctx, th.id, domainID)
	require.NoError(t, err)
	assert.Nil(t, again.FlowEndedAt)

	require.NoError(t, s.MarkFlowEnded(ctx, conv.ID, domainID))
	closed, err := s.Close(ctx, conv.ID, domainID, model.ConversationCloseReasonAgentLeave)
	require.NoError(t, err)
	require.NotNil(t, closed.FlowEndedAt)

	require.NoError(t, s.ClearFlowEnded(ctx, th.id, domainID))
	got, err := s.Get(ctx, conv.ID, domainID)
	require.NoError(t, err)
	assert.NotNil(t, got.FlowEndedAt, "a closed conversation keeps its mark")
}
