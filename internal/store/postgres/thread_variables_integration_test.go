//go:build integration

package postgres

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/model"
	queryobject "github.com/webitel/im-thread-service/internal/store/query_object"
)

type variablesFixture struct {
	t      *testing.T
	th     *itThread
	vars   *threadVariablesStore
	convs  *conversationStore
	member uuid.UUID
}

func newVariablesFixture(t *testing.T) *variablesFixture {
	t.Helper()

	tx := rolledBackTx(t)
	member := uuid.New()

	return &variablesFixture{
		t:      t,
		th:     newITThread(t, tx, member),
		vars:   NewThreadVariablesStore(tx),
		convs:  NewConversationStore(tx),
		member: member,
	}
}

func (f *variablesFixture) open() uuid.UUID {
	f.t.Helper()

	c, err := f.convs.Open(f.t.Context(), &model.Conversation{ThreadID: f.th.id, DomainID: int(itDomainID)})
	require.NoError(f.t, err)

	return c.ID
}

func (f *variablesFixture) close(id uuid.UUID) {
	f.t.Helper()

	_, err := f.convs.Close(f.t.Context(), id, int(itDomainID), model.ConversationCloseReasonFlowEnd)
	require.NoError(f.t, err)
}

func (f *variablesFixture) set(scope model.VariableScope, kv map[string]any) (*model.ThreadVariables, error) {
	f.t.Helper()

	entries := make(map[string]model.VariableEntry, len(kv))
	for k, v := range kv {
		entries[k] = model.VariableEntry{Value: v, SetBy: f.member}
	}

	return f.vars.Set(f.t.Context(), &model.SetThreadVariablesCommand{
		Member:    f.member,
		Variables: &model.ThreadVariables{ThreadID: f.th.id, Variables: entries},
		Scope:     scope,
	})
}

func (f *variablesFixture) locate(conversationID *uuid.UUID) *model.ThreadVariables {
	f.t.Helper()

	got, err := f.vars.Locate(f.t.Context(), model.LocateThreadVariablesQuery{ThreadID: f.th.id, ConversationID: conversationID})
	require.NoError(f.t, err)
	require.NotNil(f.t, got)

	return got
}

func scopes(vars *model.ThreadVariables) map[string]model.VariableScope {
	out := make(map[string]model.VariableScope, len(vars.Variables))
	for k, v := range vars.Variables {
		out[k] = v.Scope
	}

	return out
}

func TestThreadVariables_ExistingRowsAreThreadScope_Integration(t *testing.T) {
	f := newVariablesFixture(t)

	_, err := f.th.tx.Exec(t.Context(),
		`insert into im_thread.thread_variables (thread_id, variables) values ($1, jsonb_build_object('lang', jsonb_build_object('value', 'uk', 'set_by', $2::text)))`,
		f.th.id, f.member)
	require.NoError(t, err)

	conv := f.open()

	got := f.locate(nil)
	assert.Equal(t, &conv, got.ConversationID)
	assert.Equal(t, map[string]model.VariableScope{"lang": model.VariableScopeThread}, scopes(got))
}

func TestThreadVariables_ConversationScope_Integration(t *testing.T) {
	f := newVariablesFixture(t)

	first := f.open()

	got, err := f.set(model.VariableScopeUnspecified, map[string]any{"order": "1"})
	require.NoError(t, err)
	assert.Equal(t, &first, got.ConversationID)
	assert.Equal(t, map[string]model.VariableScope{"order": model.VariableScopeConversation}, scopes(got))
	assert.Equal(t, []uuid.UUID{f.member}, got.ThreadMembers)

	_, err = f.set(model.VariableScopeThread, map[string]any{"lang": "uk"})
	require.NoError(t, err)

	f.close(first)
	second := f.open()

	assert.Equal(t, map[string]model.VariableScope{"lang": model.VariableScopeThread}, scopes(f.locate(nil)),
		"a new conversation sees thread variables but not the previous conversation's")

	old := f.locate(&first)
	assert.Equal(t, &first, old.ConversationID)
	assert.Equal(t, map[string]model.VariableScope{
		"lang":  model.VariableScopeThread,
		"order": model.VariableScopeConversation,
	}, scopes(old), "a closed conversation is still readable by id")

	_, err = f.set(model.VariableScopeConversation, map[string]any{"order": "2"})
	require.NoError(t, err)

	cur := f.locate(nil)
	assert.Equal(t, &second, cur.ConversationID)
	assert.Equal(t, "2", cur.Variables["order"].Value)
	assert.Equal(t, "1", f.locate(&first).Variables["order"].Value)
}

func TestThreadVariables_ConversationWinsOverThread_Integration(t *testing.T) {
	f := newVariablesFixture(t)

	f.open()

	_, err := f.set(model.VariableScopeThread, map[string]any{"lang": "uk"})
	require.NoError(t, err)

	got, err := f.set(model.VariableScopeUnspecified, map[string]any{"lang": "en"})
	require.NoError(t, err)

	assert.Equal(t, "en", got.Variables["lang"].Value)
	assert.Equal(t, model.VariableScopeConversation, got.Variables["lang"].Scope)
}

func TestThreadVariables_NoConversation_Integration(t *testing.T) {
	f := newVariablesFixture(t)

	got, err := f.set(model.VariableScopeUnspecified, map[string]any{"lang": "uk"})
	require.NoError(t, err)
	assert.Nil(t, got.ConversationID)
	assert.Equal(t, map[string]model.VariableScope{"lang": model.VariableScopeThread}, scopes(got),
		"without a conversation the default goes to the thread")

	_, err = f.set(model.VariableScopeConversation, map[string]any{"order": "1"})
	assert.Equal(t, codes.FailedPrecondition, errors.Code(err))
}

func TestThreadVariables_LocateUnknownConversation_Integration(t *testing.T) {
	f := newVariablesFixture(t)

	foreign := uuid.New()

	_, err := f.vars.Locate(t.Context(), model.LocateThreadVariablesQuery{ThreadID: f.th.id, ConversationID: &foreign})
	assert.Equal(t, codes.NotFound, errors.Code(err))
}

func TestThreadVariables_SetByAnotherMemberIsForbidden_Integration(t *testing.T) {
	f := newVariablesFixture(t)

	f.open()

	_, err := f.set(model.VariableScopeThread, map[string]any{"lang": "uk"})
	require.NoError(t, err)

	other := uuid.New()
	_, err = f.th.tx.Exec(t.Context(), `insert into im_thread.thread_dialog (id, domain_id, thread_id, member_id) values ($1, $2, $3, $4)`,
		uuid.New(), itDomainID, f.th.id, other)
	require.NoError(t, err)

	cmd := func(scope model.VariableScope) *model.SetThreadVariablesCommand {
		return &model.SetThreadVariablesCommand{
			Member: other,
			Variables: &model.ThreadVariables{ThreadID: f.th.id, Variables: map[string]model.VariableEntry{
				"lang": {Value: "en", SetBy: other},
			}},
			Scope: scope,
		}
	}

	_, err = f.vars.Set(t.Context(), cmd(model.VariableScopeThread))
	assert.Equal(t, codes.PermissionDenied, errors.Code(err), "a thread key set by another member")

	_, err = f.vars.Set(t.Context(), cmd(model.VariableScopeConversation))
	require.NoError(t, err, "the same key in the conversation is a different variable")
}

func TestThreadVariables_FlushScope_Integration(t *testing.T) {
	f := newVariablesFixture(t)

	f.open()

	_, err := f.set(model.VariableScopeThread, map[string]any{"lang": "uk", "name": "Olena", "city": "Kyiv"})
	require.NoError(t, err)
	_, err = f.set(model.VariableScopeConversation, map[string]any{"lang": "en", "name": "Olha", "order": "1"})
	require.NoError(t, err)

	flush := func(scope model.VariableScope, keys ...string) *model.ThreadVariables {
		t.Helper()

		got, err := f.vars.Flush(t.Context(), model.FlushVariablesCommand{ThreadID: f.th.id, Member: f.member, Keys: keys, Scope: scope})
		require.NoError(t, err)

		return got
	}

	got := flush(model.VariableScopeConversation, "name")
	assert.Equal(t, "Olena", got.Variables["name"].Value, "a conversation flush uncovers the thread value")
	assert.Equal(t, model.VariableScopeThread, got.Variables["name"].Scope)

	got = flush(model.VariableScopeUnspecified, "lang")
	assert.NotContains(t, got.Variables, "lang", "the default flush removes the key from both levels")

	got = flush(model.VariableScopeThread)
	assert.Equal(t, map[string]model.VariableScope{"order": model.VariableScopeConversation}, scopes(got))

	_, err = f.vars.Flush(t.Context(), model.FlushVariablesCommand{ThreadID: f.th.id, Member: uuid.New()})
	assert.Equal(t, codes.PermissionDenied, errors.Code(err))
}

func TestThreadVariables_SetEmpty_Integration(t *testing.T) {
	f := newVariablesFixture(t)

	f.open()

	for _, scope := range []model.VariableScope{model.VariableScopeUnspecified, model.VariableScopeThread} {
		got, err := f.set(scope, nil)
		require.NoError(t, err, "scope %q: the first write of a level", scope)
		assert.Empty(t, got.Variables)

		_, err = f.set(scope, nil)
		require.NoError(t, err, "scope %q: an existing level", scope)
	}
}

func TestThreadVariables_Search_Integration(t *testing.T) {
	f := newVariablesFixture(t)

	conv := f.open()

	_, err := f.set(model.VariableScopeThread, map[string]any{"lang": "uk"})
	require.NoError(t, err)
	_, err = f.set(model.VariableScopeConversation, map[string]any{"order": "1"})
	require.NoError(t, err)

	page, err := f.vars.Search(t.Context(), model.GetThreadVariablesQuery{ThreadIDs: uuid.UUIDs{f.th.id}})
	require.NoError(t, err)
	require.Len(t, page.Items, 1, "one item per thread, not per scope")
	assert.Equal(t, &conv, page.Items[0].ConversationID)
	assert.Equal(t, map[string]model.VariableScope{
		"lang":  model.VariableScopeThread,
		"order": model.VariableScopeConversation,
	}, scopes(page.Items[0]))
}

func TestThreadVariables_ThreadSearch_Integration(t *testing.T) {
	f := newVariablesFixture(t)

	conv := f.open()

	_, err := f.set(model.VariableScopeThread, map[string]any{"lang": "uk"})
	require.NoError(t, err)
	_, err = f.set(model.VariableScopeConversation, map[string]any{"order": "1"})
	require.NoError(t, err)

	q := queryobject.NewThreadQueryObject().WithFields([]string{"id", "variables"}).WithIDFilter(f.th.id)

	threads, err := NewThreadStore(f.th.tx).Search(t.Context(), q)
	require.NoError(t, err)
	require.Len(t, threads, 1, "one row per thread, not per scope")
	require.NotNil(t, threads[0].Variables)
	assert.Equal(t, &conv, threads[0].Variables.ConversationID)
	assert.Equal(t, map[string]model.VariableScope{
		"lang":  model.VariableScopeThread,
		"order": model.VariableScopeConversation,
	}, scopes(threads[0].Variables))
}

func TestThreadVariables_SearchSkipsClosedOnly_Integration(t *testing.T) {
	f := newVariablesFixture(t)

	conv := f.open()

	_, err := f.set(model.VariableScopeConversation, map[string]any{"order": "1"})
	require.NoError(t, err)

	f.close(conv)

	page, err := f.vars.Search(t.Context(), model.GetThreadVariablesQuery{ThreadIDs: uuid.UUIDs{f.th.id}})
	require.NoError(t, err)
	assert.Empty(t, page.Items, "variables of closed conversations only")
}
