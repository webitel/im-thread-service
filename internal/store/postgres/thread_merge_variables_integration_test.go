//go:build integration

package postgres

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Integration tests for MergeThreadData over both variable layers: the
// thread-level row (conversation_id is null) and per-conversation rows.
//
//	POSTGRES_DSN=postgres://... go test -tags=integration -run MergeVariables ./internal/store/postgres/ -count=1 -v

const mergedReason = "thread_merged"

// addConversation inserts a conversation; an empty reason leaves it open.
func addConversation(t *testing.T, tx pgx.Tx, thread uuid.UUID, reason string) uuid.UUID {
	t.Helper()

	id := uuid.New()
	query := `insert into im_thread.conversation (id, domain_id, thread_id) values ($1, $2, $3)`
	args := []any{id, itDomainID, thread}

	if reason != "" {
		query = `insert into im_thread.conversation (id, domain_id, thread_id, closed_at, close_reason) values ($1, $2, $3, now(), $4)`

		args = append(args, reason)
	}

	_, err := tx.Exec(t.Context(), query, args...)
	require.NoError(t, err)

	return id
}

// putVariables inserts a variables row; a nil conversation is the thread-level row.
func putVariables(t *testing.T, tx pgx.Tx, thread uuid.UUID, conversation *uuid.UUID, vars string) {
	t.Helper()

	_, err := tx.Exec(t.Context(),
		`insert into im_thread.thread_variables (thread_id, conversation_id, variables) values ($1, $2, $3::jsonb)`,
		thread, conversation, vars)
	require.NoError(t, err)
}

// readVariables returns the row's variables, or nil when the row is absent.
func readVariables(t *testing.T, tx pgx.Tx, thread uuid.UUID, conversation *uuid.UUID) map[string]string {
	t.Helper()

	var vars map[string]string

	err := tx.QueryRow(t.Context(),
		`select variables from im_thread.thread_variables where thread_id = $1 and conversation_id is not distinct from $2`,
		thread, conversation).Scan(&vars)
	if err == pgx.ErrNoRows {
		return nil
	}

	require.NoError(t, err)

	return vars
}

func countVariables(t *testing.T, tx pgx.Tx, thread uuid.UUID) int {
	t.Helper()

	var count int
	require.NoError(t, tx.QueryRow(t.Context(),
		`select count(*) from im_thread.thread_variables where thread_id = $1`, thread).Scan(&count))

	return count
}

func TestMergeVariables_BothThreadRows_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	s := NewThreadMergeStore(tx)
	customer := uuid.New()
	survivor := newITThread(t, tx, customer)
	absorbed := newITThread(t, tx, customer)

	putVariables(t, tx, survivor.id, nil, `{"a":"survivor"}`)
	putVariables(t, tx, absorbed.id, nil, `{"a":"absorbed","b":"absorbed"}`)

	require.NoError(t, s.MergeThreadData(t.Context(), absorbed.id, survivor.id))

	want := map[string]string{"a": "survivor", "b": "absorbed"}
	assert.Equal(t, want, readVariables(t, tx, survivor.id, nil))

	require.NoError(t, s.MergeThreadData(t.Context(), absorbed.id, survivor.id), "merging twice")
	assert.Equal(t, want, readVariables(t, tx, survivor.id, nil))
	assert.Equal(t, 1, countVariables(t, tx, survivor.id))
}

func TestMergeVariables_OtherConversationsIgnored_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	s := NewThreadMergeStore(tx)
	customer := uuid.New()
	survivor := newITThread(t, tx, customer)
	absorbed := newITThread(t, tx, customer)

	first := addConversation(t, tx, absorbed.id, "flow_end")
	second := addConversation(t, tx, absorbed.id, "client_leave")
	putVariables(t, tx, absorbed.id, nil, `{"thread":"1"}`)
	putVariables(t, tx, absorbed.id, &first, `{"first":"1"}`)
	putVariables(t, tx, absorbed.id, &second, `{"second":"1"}`)

	require.NoError(t, s.MergeThreadData(t.Context(), absorbed.id, survivor.id))

	assert.Equal(t, map[string]string{"thread": "1"}, readVariables(t, tx, survivor.id, nil))
	assert.Equal(t, 1, countVariables(t, tx, survivor.id), "no conversation row on the survivor")
}

func TestMergeVariables_MergedConversationIntoOpen_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	s := NewThreadMergeStore(tx)
	customer := uuid.New()
	survivor := newITThread(t, tx, customer)
	absorbed := newITThread(t, tx, customer)

	merged := addConversation(t, tx, absorbed.id, mergedReason)
	open := addConversation(t, tx, survivor.id, "")
	putVariables(t, tx, absorbed.id, &merged, `{"a":"absorbed","b":"absorbed"}`)
	putVariables(t, tx, survivor.id, &open, `{"a":"survivor"}`)
	putVariables(t, tx, survivor.id, nil, `{"t":"survivor"}`)

	require.NoError(t, s.MergeThreadData(t.Context(), absorbed.id, survivor.id))

	want := map[string]string{"a": "survivor", "b": "absorbed"}
	assert.Equal(t, want, readVariables(t, tx, survivor.id, &open))
	assert.Equal(t, map[string]string{"t": "survivor"}, readVariables(t, tx, survivor.id, nil))

	require.NoError(t, s.MergeThreadData(t.Context(), absorbed.id, survivor.id), "merging twice")
	assert.Equal(t, want, readVariables(t, tx, survivor.id, &open))
	assert.Equal(t, map[string]string{"t": "survivor"}, readVariables(t, tx, survivor.id, nil))
	assert.Equal(t, 2, countVariables(t, tx, survivor.id))
}

func TestMergeVariables_OpenWithoutRowCreated_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	s := NewThreadMergeStore(tx)
	customer := uuid.New()
	survivor := newITThread(t, tx, customer)
	absorbed := newITThread(t, tx, customer)

	merged := addConversation(t, tx, absorbed.id, mergedReason)
	open := addConversation(t, tx, survivor.id, "")
	putVariables(t, tx, absorbed.id, &merged, `{"a":"absorbed"}`)

	require.NoError(t, s.MergeThreadData(t.Context(), absorbed.id, survivor.id))

	assert.Equal(t, map[string]string{"a": "absorbed"}, readVariables(t, tx, survivor.id, &open))
}

func TestMergeVariables_NoOpenConversationSkipped_Integration(t *testing.T) {
	tests := []struct {
		name   string
		closed bool
	}{
		{name: "no conversation"},
		{name: "only closed conversation", closed: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tx := rolledBackTx(t)
			s := NewThreadMergeStore(tx)
			customer := uuid.New()
			survivor := newITThread(t, tx, customer)
			absorbed := newITThread(t, tx, customer)

			merged := addConversation(t, tx, absorbed.id, mergedReason)
			putVariables(t, tx, absorbed.id, &merged, `{"conv":"1"}`)
			putVariables(t, tx, absorbed.id, nil, `{"thread":"1"}`)

			if tt.closed {
				closed := addConversation(t, tx, survivor.id, "flow_end")
				putVariables(t, tx, survivor.id, &closed, `{"old":"1"}`)
			}

			require.NoError(t, s.MergeThreadData(t.Context(), absorbed.id, survivor.id))

			assert.Equal(t, map[string]string{"thread": "1"}, readVariables(t, tx, survivor.id, nil))

			wantRows := 1
			if tt.closed {
				wantRows = 2
			}

			assert.Equal(t, wantRows, countVariables(t, tx, survivor.id), "conversation variables are not copied")
		})
	}
}
