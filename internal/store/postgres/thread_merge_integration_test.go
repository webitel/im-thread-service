//go:build integration

package postgres

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/webitel/webitel-go-kit/pkg/errors"
	"google.golang.org/grpc/codes"

	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/domain/shared"
	queryobject "github.com/webitel/im-thread-service/internal/store/query_object"
)

// Integration tests for the contact-merge store and the merged history read
// against the real im_* schema (with the thread_merge migration applied), in
// one transaction that is always rolled back; all data is synthetic.
//
//	POSTGRES_DSN=postgres://... go test -tags=integration -run ThreadMerge ./internal/store/postgres/ -count=1 -v

// directBotThread creates a direct thread of customer and bot, both owners,
// with the bot as owner bot.
func directBotThread(t *testing.T, th *itThread, customer, bot uuid.UUID) {
	t.Helper()

	ctx := context.Background()

	_, err := th.tx.Exec(ctx, `update im_thread.thread set kind = $2, owner_bot_id = $3 where id = $1`,
		th.id, int(model.ThreadDirect), th.member[bot])
	require.NoError(t, err)

	_, err = th.tx.Exec(ctx, `update im_thread.thread_dialog set thread_role = $2 where thread_id = $1`, th.id, int(model.RoleOwner))
	require.NoError(t, err)

	_, err = th.tx.Exec(ctx, `update im_thread.thread_dialog set is_bot = true where id = $1`, th.member[bot])
	require.NoError(t, err)
}

func TestThreadMergeStore_SourcesAndAbsorbable_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	ctx := t.Context()
	s := NewThreadMergeStore(tx)

	guest, customer, bot, otherBot := uuid.New(), uuid.New(), uuid.New(), uuid.New()

	survivor := newITThread(t, tx, guest, bot)
	directBotThread(t, survivor, guest, bot)

	old := newITThread(t, tx, customer, bot)
	directBotThread(t, old, customer, bot)

	other := newITThread(t, tx, customer, otherBot)
	directBotThread(t, other, customer, otherBot)

	sources, err := s.ListSources(ctx, int(itDomainID), guest, customer)
	require.NoError(t, err)
	require.Len(t, sources, 1)
	assert.Equal(t, survivor.id, sources[0].ThreadID)
	assert.Equal(t, survivor.member[guest], sources[0].DialogID)
	assert.False(t, sources[0].HandedOver)
	require.NotNil(t, sources[0].BotContactID)
	assert.Equal(t, bot, *sources[0].BotContactID)

	ids, err := s.ListAbsorbable(ctx, int(itDomainID), survivor.id, customer, bot)
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{old.id}, ids, "only the thread with the same bot")

	dialog, err := s.FindDialog(ctx, survivor.id, guest)
	require.NoError(t, err)
	require.NotNil(t, dialog)
	assert.Equal(t, survivor.member[guest], dialog.ID)

	require.NoError(t, s.Record(ctx, &model.ThreadMerge{
		AbsorbedThreadID: old.id, SurvivorThreadID: survivor.id, DomainID: int(itDomainID),
		SourceContactID: guest, TargetContactID: customer,
	}))
	require.NoError(t, s.Record(ctx, &model.ThreadMerge{
		AbsorbedThreadID: old.id, SurvivorThreadID: survivor.id, DomainID: int(itDomainID),
		SourceContactID: guest, TargetContactID: customer,
	}), "recording twice is a no-op")

	ids, err = s.ListAbsorbable(ctx, int(itDomainID), survivor.id, customer, bot)
	require.NoError(t, err)
	assert.Empty(t, ids, "an absorbed thread is not absorbed again")

	absorbed, err := s.ListAbsorbed(ctx, survivor.id, customer)
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{old.id}, absorbed)

	// Hand-over done: the guest left with identity_linked, the customer is a member.
	_, err = tx.Exec(ctx, `update im_thread.thread_dialog set deleted_at = now(), leave_reason = $2 where id = $1`,
		survivor.member[guest], model.LeaveReasonIdentityLinked)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `insert into im_thread.thread_dialog (domain_id, thread_id, member_id, thread_role) values ($1, $2, $3, $4)`,
		itDomainID, survivor.id, customer, int(model.RoleOwner))
	require.NoError(t, err)

	sources, err = s.ListSources(ctx, int(itDomainID), guest, customer)
	require.NoError(t, err)
	require.Len(t, sources, 1)
	assert.True(t, sources[0].HandedOver, "a retry sees the handed-over thread")

	dialog, err = s.FindDialog(ctx, survivor.id, guest)
	require.NoError(t, err)
	assert.Nil(t, dialog)
}

func TestThreadMergeStore_MergeThreadData_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	ctx := t.Context()
	s := NewThreadMergeStore(tx)

	customer := uuid.New()
	survivor := newITThread(t, tx, customer)
	absorbed := newITThread(t, tx, customer)

	_, err := tx.Exec(ctx, `insert into im_thread.thread_variables (thread_id, variables) values ($1, '{"a":"survivor"}'), ($2, '{"a":"absorbed","b":"absorbed"}')`,
		survivor.id, absorbed.id)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `update im_thread.thread set crm_contact_id = '42', crm_contact_source = 2 where id = $1`, absorbed.id)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `insert into im_thread.thread_contact_candidate (thread_id, domain_id, crm_contact_id, trust) values ($1, $2, '42', 1)`,
		absorbed.id, itDomainID)
	require.NoError(t, err)

	require.NoError(t, s.MergeThreadData(ctx, absorbed.id, survivor.id))
	require.NoError(t, s.MergeThreadData(ctx, absorbed.id, survivor.id), "merging twice changes nothing")

	var vars map[string]string
	require.NoError(t, tx.QueryRow(ctx, `select variables from im_thread.thread_variables where thread_id = $1`, survivor.id).Scan(&vars))
	assert.Equal(t, map[string]string{"a": "survivor", "b": "absorbed"}, vars)

	var crm *string
	require.NoError(t, tx.QueryRow(ctx, `select crm_contact_id from im_thread.thread where id = $1`, survivor.id).Scan(&crm))
	require.NotNil(t, crm)
	assert.Equal(t, "42", *crm)

	var candidates int
	require.NoError(t, tx.QueryRow(ctx, `select count(*) from im_thread.thread_contact_candidate where thread_id = $1`, survivor.id).Scan(&candidates))
	assert.Equal(t, 1, candidates)
}

func TestThreadMerge_HistoryFollowsChains_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	ctx := t.Context()
	s := NewThreadMergeStore(tx)

	customer := uuid.New()
	c := newITThread(t, tx, customer)
	b := newITThread(t, tx, customer)
	a := newITThread(t, tx, customer)

	msgC, _ := c.message(t, model.MessageTypeText, customer, nil)
	msgB, _ := b.message(t, model.MessageTypeText, customer, nil)
	msgA, _ := a.message(t, model.MessageTypeText, customer, nil)

	// a absorbed into b, b into c.
	for _, m := range []*model.ThreadMerge{
		{AbsorbedThreadID: a.id, SurvivorThreadID: b.id},
		{AbsorbedThreadID: b.id, SurvivorThreadID: c.id},
	} {
		m.DomainID, m.SourceContactID, m.TargetContactID = int(itDomainID), uuid.New(), customer
		require.NoError(t, s.Record(ctx, m))
	}

	messages, err := NewMessageHistoryStore(tx).Search(ctx, queryobject.NewMessageHistoryQuery().
		WithFields([]string{"id", "thread_id"}).
		WithThreadIDsFilter(c.id))
	require.NoError(t, err)

	got := map[uuid.UUID]uuid.UUID{}
	for _, m := range messages {
		got[m.ID] = m.ThreadID
	}

	assert.Equal(t, map[uuid.UUID]uuid.UUID{msgC: c.id, msgB: b.id, msgA: a.id}, got,
		"absorbed messages keep their own thread")

	messages, err = NewMessageHistoryStore(tx).Search(ctx, queryobject.NewMessageHistoryQuery().
		WithFields([]string{"id"}).
		WithThreadIDsFilter(a.id))
	require.NoError(t, err)
	require.Len(t, messages, 1, "the absorbed thread alone shows only its own history")
	assert.Equal(t, msgA, messages[0].ID)
}

func TestThreadMerge_ConversationCloseReason_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	ctx := t.Context()
	th := newITThread(t, tx, uuid.New())
	s := NewConversationStore(tx)

	conv, err := s.Open(ctx, &model.Conversation{ThreadID: th.id, DomainID: int(itDomainID)})
	require.NoError(t, err)

	closed, err := s.Close(ctx, conv.ID, int(itDomainID), model.ConversationCloseReasonThreadMerged)
	require.NoError(t, err)
	assert.Equal(t, model.ConversationCloseReasonThreadMerged, *closed.CloseReason)
}

// An absorbed thread is read-only: its remaining members cannot resolve it as
// a send target, while the customer's sends to the bot land in the survivor.
func TestThreadMerge_AbsorbedThreadIsReadOnly_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	ctx := t.Context()
	threads := NewThreadStore(tx)

	customer, bot, operator := uuid.New(), uuid.New(), uuid.New()

	survivor := newITThread(t, tx, customer, bot)
	directBotThread(t, survivor, customer, bot)

	old := newITThread(t, tx, customer, bot, operator)
	directBotThread(t, old, customer, bot)

	toOld := shared.Peer{ID: old.id, Type: shared.PeerThread}

	resolved, err := threads.ResolveThread(ctx, model.ResolveThreadQuery{From: shared.Peer{ID: bot, Type: shared.PeerContact}, To: toOld})
	require.NoError(t, err)
	require.NotNil(t, resolved, "before the merge the bot can write into the thread")

	require.NoError(t, NewThreadMergeStore(tx).Record(ctx, &model.ThreadMerge{
		AbsorbedThreadID: old.id, SurvivorThreadID: survivor.id, DomainID: int(itDomainID),
		SourceContactID: uuid.New(), TargetContactID: customer,
	}))

	_, err = tx.Exec(ctx, `update im_thread.thread_dialog set deleted_at = now(), leave_reason = $2 where id = $1`,
		old.member[customer], model.LeaveReasonThreadMerged)
	require.NoError(t, err)

	for name, from := range map[string]uuid.UUID{"bot": bot, "operator": operator, "customer": customer} {
		_, err = threads.ResolveThread(ctx, model.ResolveThreadQuery{From: shared.Peer{ID: from, Type: shared.PeerContact}, To: toOld})
		require.Error(t, err, "%s must not write into the absorbed thread", name)
		assert.Equal(t, codes.PermissionDenied, errors.Code(err), name)
	}

	resolved, err = threads.ResolveThread(ctx, model.ResolveThreadQuery{
		From: shared.Peer{ID: customer, Type: shared.PeerContact},
		To:   shared.Peer{ID: bot, Type: shared.PeerContact},
	})
	require.NoError(t, err)
	require.NotNil(t, resolved)
	assert.Equal(t, survivor.id, resolved.ID, "a send to the bot goes to the survivor")
}
