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
	queryobject "github.com/webitel/im-thread-service/internal/store/query_object"
)

// Integration tests for the message search scope and the survivor thread after
// contact merges, in one rolled-back transaction with synthetic data.
//
//	POSTGRES_DSN=postgres://... go test -tags=integration -run 'MergedSearch|SurvivorThread' ./internal/store/postgres/ -count=1 -v

func recordMerge(t *testing.T, tx pgx.Tx, absorbed, survivor uuid.UUID) {
	t.Helper()

	require.NoError(t, NewThreadMergeStore(tx).Record(context.Background(), &model.ThreadMerge{
		AbsorbedThreadID: absorbed, SurvivorThreadID: survivor, DomainID: int(itDomainID),
		SourceContactID: uuid.New(), TargetContactID: uuid.New(),
	}))
}

func messageAt(t *testing.T, th *itThread, sender uuid.UUID, createdAt time.Time) uuid.UUID {
	t.Helper()

	id, _ := th.message(t, model.MessageTypeText, sender, nil)

	_, err := th.tx.Exec(context.Background(), `update im_message.messages set created_at = $2 where id = $1`, id, createdAt)
	require.NoError(t, err)

	return id
}

func memberSince(t *testing.T, th *itThread, contact uuid.UUID, joinedAt time.Time) {
	t.Helper()

	_, err := th.tx.Exec(context.Background(), `update im_thread.thread_dialog set created_at = $2 where id = $1`,
		th.member[contact], joinedAt)
	require.NoError(t, err)
}

func memberBetween(t *testing.T, th *itThread, contact uuid.UUID, window [2]time.Time) {
	t.Helper()

	_, err := th.tx.Exec(context.Background(), `update im_thread.thread_dialog set created_at = $2, deleted_at = $3 where id = $1`,
		th.member[contact], window[0], window[1])
	require.NoError(t, err)
}

func TestThreadMerge_MergedSearchScope_Integration(t *testing.T) {
	tx := rolledBackTx(t)

	start := time.Now().Add(-24 * time.Hour)
	at := func(hours int) time.Time { return start.Add(time.Duration(hours) * time.Hour) }

	guest, customer, bot := uuid.New(), uuid.New(), uuid.New()
	operator, former, outsider := uuid.New(), uuid.New(), uuid.New()
	firstOperator, middleOperator, leftOperator := uuid.New(), uuid.New(), uuid.New()

	// first was absorbed into middle, middle into survivor.
	survivor := newITThread(t, tx, guest, customer, bot, operator, former)
	middle := newITThread(t, tx, customer, bot, middleOperator)
	first := newITThread(t, tx, customer, bot, firstOperator, leftOperator)
	unrelated := newITThread(t, tx, bot)

	early := messageAt(t, first, bot, at(1))
	firstMsg := messageAt(t, first, customer, at(3))
	middleMsg := messageAt(t, middle, customer, at(5))
	guestMsg := messageAt(t, survivor, guest, at(7))
	botMsg := messageAt(t, survivor, bot, at(9))
	messageAt(t, unrelated, bot, at(11))

	// The hand-over: the customer joins the survivor after its history.
	mergedAt := at(12)

	memberBetween(t, survivor, guest, [2]time.Time{at(6), mergedAt})
	memberSince(t, survivor, customer, mergedAt)
	memberBetween(t, survivor, former, [2]time.Time{at(8), at(10)})
	memberBetween(t, middle, customer, [2]time.Time{at(4), mergedAt})
	memberBetween(t, first, customer, [2]time.Time{at(2), mergedAt})
	memberBetween(t, first, leftOperator, [2]time.Time{at(2), at(4)})
	memberSince(t, first, firstOperator, at(2))
	memberSince(t, middle, middleOperator, at(6))

	recordMerge(t, tx, first.id, middle.id)
	recordMerge(t, tx, middle.id, survivor.id)

	all := []uuid.UUID{early, firstMsg, middleMsg, guestMsg, botMsg}

	tests := []struct {
		name    string
		caller  uuid.UUID
		threads []uuid.UUID
		want    []uuid.UUID
	}{
		{name: "AC1 target finds guest messages", caller: customer, want: all},
		{name: "AC1 target finds guest messages in the thread", caller: customer, threads: []uuid.UUID{survivor.id}, want: all},
		{name: "AC4 operator finds absorbed messages", caller: operator, want: all},
		{name: "AC4 operator finds absorbed messages in the thread", caller: operator, threads: []uuid.UUID{survivor.id}, want: all},
		{name: "member of the middle thread sees it and what it absorbed", caller: middleOperator, want: []uuid.UUID{early, firstMsg, middleMsg}},
		{name: "member of the first thread sees only it", caller: firstOperator, want: []uuid.UUID{early, firstMsg}},
		{name: "AC5 closed membership of the survivor keeps its window", caller: former, want: []uuid.UUID{botMsg}},
		{name: "AC5 closed membership of the survivor keeps its window in the thread", caller: former, threads: []uuid.UUID{survivor.id}, want: []uuid.UUID{botMsg}},
		{name: "AC5 closed membership of an absorbed thread keeps its window", caller: leftOperator, want: []uuid.UUID{firstMsg}},
		{name: "AC5 non-member finds nothing", caller: outsider, want: []uuid.UUID{}},
		{name: "AC5 non-member finds nothing in the thread", caller: outsider, threads: []uuid.UUID{survivor.id}, want: []uuid.UUID{}},
	}

	for _, tt := range tests {
		// Sequential: the subtests share one transaction.
		t.Run(tt.name, func(t *testing.T) {
			messages, err := NewMessageHistoryStore(tx).Search(t.Context(), queryobject.NewMessageSearchQuery().
				WithFields([]string{"id", "thread_id"}).
				WithDomainIDFilter(int(itDomainID)).
				WithThreadIDsFilter(tt.threads...).
				WithCallerScope(tt.caller))
			require.NoError(t, err)

			got := []uuid.UUID{}
			for _, m := range messages {
				got = append(got, m.ID)
			}

			assert.ElementsMatch(t, tt.want, got)
		})
	}
}

func TestThreadMerge_SurvivorThread_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	customer := uuid.New()

	survivor := newITThread(t, tx, customer)
	middle := newITThread(t, tx, customer)
	first := newITThread(t, tx, customer)
	sibling := newITThread(t, tx, customer)
	unrelated := newITThread(t, tx, customer)

	recordMerge(t, tx, first.id, middle.id)
	recordMerge(t, tx, middle.id, survivor.id)
	recordMerge(t, tx, sibling.id, survivor.id)

	type threads struct{ stored, survivor uuid.UUID }

	all := []*itThread{survivor, middle, first, sibling, unrelated}
	want := map[uuid.UUID]threads{}
	ids := make([]uuid.UUID, 0, len(all))

	for _, th := range all {
		id, _ := th.message(t, model.MessageTypeText, customer, nil)
		ids = append(ids, id)
		want[id] = threads{stored: th.id}
	}

	for _, i := range []int{1, 2, 3} {
		want[ids[i]] = threads{stored: want[ids[i]].stored, survivor: survivor.id}
	}

	fields := []string{"id", "thread_id"}
	queries := map[string]queryobject.QueryObject{
		"search messages": queryobject.NewMessageSearchQuery().WithFields(fields).WithCallerScope(customer).WithSurvivorThread(),
		"history":         queryobject.NewMessageHistoryQuery().WithFields(fields).WithIDsFilter(ids...).WithSurvivorThread(),
	}

	for name, query := range queries {
		// Sequential: the subtests share one transaction.
		t.Run(name, func(t *testing.T) {
			messages, err := NewMessageHistoryStore(tx).Search(t.Context(), query)
			require.NoError(t, err)

			got := map[uuid.UUID]threads{}

			for _, m := range messages {
				item := threads{stored: m.ThreadID}
				if m.SurvivorThreadID != nil {
					item.survivor = *m.SurvivorThreadID
				}

				got[m.ID] = item
			}

			assert.Equal(t, want, got)
		})
	}
}
