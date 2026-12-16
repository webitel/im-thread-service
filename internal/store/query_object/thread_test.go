package queryobject

import (
	"fmt"
	"strings"
	"testing"
	"unicode"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/webitel/im-thread-service/internal/service/dto"
)

// stripSpaces removes all whitespace so structural SQL assertions are insensitive to the exact
// spacing produced by CompactSQL (which drops spaces around punctuation).
func stripSpaces(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}

		return r
	}, s)
}

func assertSQLContains(t *testing.T, sql, fragment string) {
	t.Helper()
	assert.Contains(t, stripSpaces(sql), stripSpaces(fragment))
}

// argValues renders args as strings so value assertions don't depend on whether squirrel stored a
// uuid.UUID or its driver.Valuer string form.
func argValues(args []any) []string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = fmt.Sprintf("%v", a)
	}

	return out
}

func TestThreadQuery_WithSearchFilter_MatchesSubjectMembersAndVariables(t *testing.T) {
	sql, args, err := NewThreadQueryObject().
		WithSearchFilter("380671234567").
		ToSQL()
	require.NoError(t, err)

	assertSQLContains(t, sql, "t.subject ilike")
	assertSQLContains(t, sql, "ds.title ilike")
	assertSQLContains(t, sql, "join im_contact.contact contact on contact.id = member.member_id")
	assertSQLContains(t, sql, "contact.name ilike $3 or contact.username ilike $4")
	assertSQLContains(t, sql, "from im_thread.thread_variables vars, jsonb_each(vars.variables) entry")
	assertSQLContains(t, sql, "coalesce(entry.value->>'value', entry.value #>> '{}', '') ilike")

	// One pattern per matched column; the direct-settings join must be present for ds.title to resolve.
	require.Len(t, args, 5)
	assert.Equal(t, []string{"%380671234567%", "%380671234567%", "%380671234567%", "%380671234567%", "%380671234567%"}, argValues(args))
	assertSQLContains(t, sql, "LEFT JOIN im_thread.direct_settings ds")
}

func TestThreadQuery_WithSearchFilter_EscapesWildcards(t *testing.T) {
	_, args, err := NewThreadQueryObject().
		WithSearchFilter("50%_off").
		ToSQL()
	require.NoError(t, err)

	require.NotEmpty(t, args)
	assert.Equal(t, `%50\%\_off%`, args[0])
}

func TestThreadQuery_WithSearchFilter_EmptyTermIsNoOp(t *testing.T) {
	sql, args, err := NewThreadQueryObject().
		WithSearchFilter("").
		ToSQL()
	require.NoError(t, err)

	assert.NotContains(t, sql, "ilike")
	assert.Empty(t, args)
}

func TestThreadQuery_WithParticipantsFilter_SingleParticipant(t *testing.T) {
	selfID := uuid.New()

	query := NewThreadQueryObject().
		WithParticipantsFilter(selfID, []int{7}, dto.ContactIdentity{Sub: "sub-1", Iss: "telegram"})

	sql, args, err := query.ToSQL()
	require.NoError(t, err)

	// CTE resolves (iss, sub) -> contact id, scoped by domain.
	assertSQLContains(t, sql, "WITH participant_contacts AS (")
	assertSQLContains(t, sql, "SELECT c.id FROM im_contact.contact c")
	assertSQLContains(t, sql, "c.domain_id IN (")
	assertSQLContains(t, sql, "(c.issuer_id, c.subject_id) IN ((")

	// Self scope + membership over the CTE.
	assertSQLContains(t, sql, "td.member_id =")
	assertSQLContains(t, sql, "td.deleted_at IS NULL")
	assertSQLContains(t, sql, "SELECT id FROM participant_contacts")
	assertSQLContains(t, sql, "HAVING COUNT(DISTINCT td2.member_id) = (SELECT COUNT(*) FROM participant_contacts)")

	// Prefix args lead the slice (domain, iss, sub), then the self-scope arg.
	require.Len(t, args, 4)
	assert.Equal(t, []string{"7", "telegram", "sub-1", selfID.String()}, argValues(args))
}

func TestThreadQuery_WithParticipantsFilter_MultipleParticipants(t *testing.T) {
	selfID := uuid.New()

	query := NewThreadQueryObject().
		WithParticipantsFilter(selfID, []int{7},
			dto.ContactIdentity{Sub: "sub-1", Iss: "telegram"},
			dto.ContactIdentity{Sub: "sub-2", Iss: "whatsapp"},
		)

	sql, args, err := query.ToSQL()
	require.NoError(t, err)

	// Two (iss, sub) tuples in the CTE.
	assertSQLContains(t, sql, "(c.issuer_id, c.subject_id) IN ((")
	// The HAVING count enforces that every participant is a member (AND semantics).
	assertSQLContains(t, sql, "HAVING COUNT(DISTINCT td2.member_id) = (SELECT COUNT(*) FROM participant_contacts)")

	// domain, iss1, sub1, iss2, sub2, self
	require.Len(t, args, 6)
	assert.Equal(t, []string{"7", "telegram", "sub-1", "whatsapp", "sub-2", selfID.String()}, argValues(args))
}

func TestThreadQuery_WithParticipantsFilter_NoDomain_OmitsDomainClause(t *testing.T) {
	selfID := uuid.New()

	query := NewThreadQueryObject().
		WithParticipantsFilter(selfID, nil, dto.ContactIdentity{Sub: "sub-1", Iss: "telegram"})

	sql, args, err := query.ToSQL()
	require.NoError(t, err)

	// CTE still present, but without the domain scoping clause.
	assertSQLContains(t, sql, "WITH participant_contacts AS (")
	assert.NotContains(t, stripSpaces(sql), "c.domain_idIN(")
	// Self scope is still enforced (the security boundary).
	assertSQLContains(t, sql, "td.member_id =")

	// iss, sub, self
	require.Len(t, args, 3)
	assert.Equal(t, []string{"telegram", "sub-1", selfID.String()}, argValues(args))
}

func TestThreadQuery_WithParticipantsFilter_NoParticipants_NoOp(t *testing.T) {
	selfID := uuid.New()

	query := NewThreadQueryObject().
		WithParticipantsFilter(selfID, []int{7})

	sql, args, err := query.ToSQL()
	require.NoError(t, err)

	assert.NotContains(t, sql, "participant_contacts")
	assert.Empty(t, args)
}

func TestThreadQuery_WithParticipantsFilter_NilSelf_NoOp(t *testing.T) {
	query := NewThreadQueryObject().
		WithParticipantsFilter(uuid.Nil, []int{7}, dto.ContactIdentity{Sub: "sub-1", Iss: "telegram"})

	sql, args, err := query.ToSQL()
	require.NoError(t, err)

	assert.NotContains(t, sql, "participant_contacts")
	assert.Empty(t, args)
}

// TestThreadQuery_WithParticipantsFilter_ComposesWithOtherFilters verifies the CTE prefix args stay
// at the head of the arg slice even when other filters (which append WHERE args) are present — the
// Dollar placeholder renumbering depends on this ordering holding.
func TestThreadQuery_WithParticipantsFilter_ComposesWithOtherFilters(t *testing.T) {
	selfID := uuid.New()

	query := NewThreadQueryObject().
		WithSubject().
		WithDomainIDFilter(7).
		WithoutDeletedAtFilter().
		WithSort("-created_at").
		WithParticipantsFilter(selfID, []int{7}, dto.ContactIdentity{Sub: "sub-1", Iss: "telegram"})

	sql, args, err := query.ToSQL()
	require.NoError(t, err)

	assertSQLContains(t, sql, "WITH participant_contacts AS (")
	assertSQLContains(t, sql, "t.domain_id IN (") // from WithDomainIDFilter
	assertSQLContains(t, sql, "ORDER BY t.created_at DESC")

	// Prefix (CTE) args must come first regardless of when other filters were applied.
	require.GreaterOrEqual(t, len(args), 4)
	values := argValues(args)
	assert.Equal(t, "7", values[0])        // CTE domain
	assert.Equal(t, "telegram", values[1]) // iss
	assert.Equal(t, "sub-1", values[2])    // sub
	assert.Contains(t, values, selfID.String())
}

// TestThreadQuery_WithTagsFilter_MatchesSubsetOfThreadsTags is the shape that matters for AND
// semantics: a thread carrying more tags than were searched for must still match, as long as it
// carries every searched tag. The WHERE clause below filters thread_tag rows to the searched tags
// *before* GROUP BY, so HAVING COUNT(DISTINCT tag) = N compares against the searched-tag count, not
// against how many tags the thread has in total.
func TestThreadQuery_WithTagsFilter_MatchesSubsetOfThreadsTags(t *testing.T) {
	selfID := uuid.New()

	query := NewThreadQueryObject().WithTagsFilter(selfID, "work")

	sql, args, err := query.ToSQL()
	require.NoError(t, err)

	assertSQLContains(t, sql, "t.id IN (")
	assertSQLContains(t, sql, "SELECT thread_id FROM im_thread.thread_tag")
	assertSQLContains(t, sql, "WHERE contact_id =")
	assertSQLContains(t, sql, "AND tag = ANY(")
	assertSQLContains(t, sql, "GROUP BY thread_id")
	assertSQLContains(t, sql, "HAVING COUNT(DISTINCT tag) =")

	require.Len(t, args, 3)
	assert.Equal(t, selfID, args[0])
	assert.Equal(t, []string{"work"}, args[1]) // one searched tag, regardless of how many the thread has
	assert.Equal(t, 1, args[2])                // HAVING compares against len(searched tags), not the thread's tag count
}

func TestThreadQuery_WithTagsFilter_MultipleTags_ANDSemantics(t *testing.T) {
	selfID := uuid.New()

	query := NewThreadQueryObject().WithTagsFilter(selfID, "work", "urgent")

	_, args, err := query.ToSQL()
	require.NoError(t, err)

	require.Len(t, args, 3)
	assert.Equal(t, []string{"work", "urgent"}, args[1])
	assert.Equal(t, 2, args[2])
}

func TestThreadQuery_WithTagsFilter_NilSelf_NoOp(t *testing.T) {
	query := NewThreadQueryObject().WithTagsFilter(uuid.Nil, "work")

	sql, _, err := query.ToSQL()
	require.NoError(t, err)
	assert.NotContains(t, sql, "thread_tag")
}

func TestThreadQuery_WithTagsFilter_NoTags_NoOp(t *testing.T) {
	query := NewThreadQueryObject().WithTagsFilter(uuid.New())

	sql, _, err := query.ToSQL()
	require.NoError(t, err)
	assert.NotContains(t, sql, "thread_tag")
}

func TestThreadQuery_WithFields_Source_JoinsSourceRef(t *testing.T) {
	sql, _, err := NewThreadQueryObject().
		WithFields([]string{"id", "source"}).
		ToSQL()
	require.NoError(t, err)

	assertSQLContains(t, sql, "from im_thread.thread_dialog sd")
	assertSQLContains(t, sql, "im_thread.source_ref src on src.gate_id = srcv.gate_id")
	assertSQLContains(t, sql, "jsonb_build_object('id', srcv.gate_id, 'name', coalesce(src.name, '')")
	assertSQLContains(t, sql, "as source")
}

func TestThreadQuery_WithFields_WithoutSource_NoSourceRefJoin(t *testing.T) {
	sql, _, err := NewThreadQueryObject().
		WithFields([]string{"id"}).
		ToSQL()
	require.NoError(t, err)

	assert.NotContains(t, sql, "source_ref")
}

func TestThreadQuery_Search_QueueSelectedAndSortedNullsLast(t *testing.T) {
	selfID := uuid.New()

	sql, _, err := NewThreadQueryObject().
		WithSubject().
		WithFields([]string{"id", "queue"}).
		WithSort("-queue_name").
		WithoutDeletedAtFilter().
		WithContactIDFilter(selfID).
		ToSQL()
	require.NoError(t, err)

	assertSQLContains(t, sql, "im_thread.queue_ref qr")
	assertSQLContains(t, sql, "case when qr.queue_id is null then null")
	assertSQLContains(t, sql, "jsonb_build_object('id', qr.queue_id")
	assertSQLContains(t, sql, "ORDER BY qr.name DESC NULLS LAST")
}

func TestThreadQuery_Search_QueueAbsentWhenNoQueueRef(t *testing.T) {
	// queue is null unless the caller's own dialog has a queue_id AND a non-deleted queue_ref row exists.
	sql, _, err := NewThreadQueryObject().
		WithFields([]string{"id", "queue"}).
		WithContactIDFilter(uuid.New()).
		ToSQL()
	require.NoError(t, err)

	assertSQLContains(t, sql, "qr.queue_id is null then null")
	assertSQLContains(t, sql, "qr.queue_id = td.queue_id and qr.deleted = false")
	assert.NotContains(t, sql, "'name', '')")
}

func TestThreadQuery_WithSort_SourceNameNullsLast(t *testing.T) {
	sql, _, err := NewThreadQueryObject().
		WithFields([]string{"id"}).
		WithSort("+source_name").
		ToSQL()
	require.NoError(t, err)

	assertSQLContains(t, sql, "ORDER BY src.name ASC NULLS LAST")
	assertSQLContains(t, sql, "im_thread.source_ref src")
}

func TestThreadQuery_SortOnlyFields_NotSelected(t *testing.T) {
	sql, _, err := NewThreadQueryObject().
		WithFields([]string{"id", "source_name", "queue_name"}).
		ToSQL()
	require.NoError(t, err)

	assert.NotContains(t, sql, "as source_name")
	assert.NotContains(t, sql, "as queue_name")
	// Only the valid selectable field ("id") is selected; the sort-only fields are ignored.
	assertSQLContains(t, sql, "t.id as id")
	assert.NotContains(t, sql, "as subject")
}

func TestThreadQuery_Unscoped_QueueIsNullAndNoQueueRefJoin(t *testing.T) {
	sql, _, err := NewThreadQueryObject().
		WithIDFilter(uuid.New()).
		WithFields([]string{"queue"}).
		ToSQL()
	require.NoError(t, err)

	assertSQLContains(t, sql, "null::jsonb as queue")
	assert.NotContains(t, sql, "queue_ref")
}

func TestThreadQuery_Defaults_SelfScopedIncludesSourceAndQueue(t *testing.T) {
	sql, _, err := NewThreadQueryObject().
		WithContactIDFilter(uuid.New()).
		ToSQL()
	require.NoError(t, err)

	assertSQLContains(t, sql, "as source")
	assertSQLContains(t, sql, "as queue")
}

func TestThreadQuery_Defaults_UnscopedIncludesSourceExcludesQueue(t *testing.T) {
	sql, _, err := NewThreadQueryObject().
		WithIDFilter(uuid.New()).
		ToSQL()
	require.NoError(t, err)

	assertSQLContains(t, sql, "as source")
	assert.NotContains(t, sql, "as queue")
}

func TestThreadQuery_QueueOwner_ResolvesQueueWithoutFilteringThreads(t *testing.T) {
	callerID := uuid.New()

	sql, args, err := NewThreadQueryObject().
		WithIDFilter(uuid.New()).
		WithQueueOwner(callerID).
		WithFields([]string{"id", "queue"}).
		ToSQL()
	require.NoError(t, err)

	// The caller's row is left-joined, so a non-member (e.g. a preview owner) still gets the thread.
	assertSQLContains(t, sql, "LEFT JOIN im_thread.thread_dialog qtd on qtd.thread_id = t.id")
	assertSQLContains(t, sql, "qtd.deleted_at is null")
	assertSQLContains(t, sql, "qr.queue_id = qtd.queue_id and qr.deleted = false")
	assertSQLContains(t, sql, "case when qr.queue_id is null then null")
	assert.NotContains(t, sql, "JOIN im_thread.thread_dialog td")
	assert.Contains(t, args, callerID)
}

func TestThreadQuery_QueueOwner_NilKeepsQueueNull(t *testing.T) {
	sql, _, err := NewThreadQueryObject().
		WithIDFilter(uuid.New()).
		WithQueueOwner(uuid.Nil).
		WithFields([]string{"queue"}).
		ToSQL()
	require.NoError(t, err)

	assertSQLContains(t, sql, "null::jsonb as queue")
	assert.NotContains(t, sql, "queue_ref")
}

func TestThreadQuery_QueueOwner_DefaultsUnchanged(t *testing.T) {
	sql, _, err := NewThreadQueryObject().
		WithIDFilter(uuid.New()).
		WithQueueOwner(uuid.New()).
		ToSQL()
	require.NoError(t, err)

	assert.NotContains(t, sql, "as queue")
	assert.NotContains(t, sql, "qtd")
}

func TestThreadQuery_WithExcludeTagsFilter_DropsThreadsWithAnyTag(t *testing.T) {
	selfID := uuid.New()

	query := NewThreadQueryObject().WithExcludeTagsFilter(selfID, "snoozed", "archived")

	sql, args, err := query.ToSQL()
	require.NoError(t, err)

	assertSQLContains(t, sql, "NOT EXISTS (")
	assertSQLContains(t, sql, "SELECT 1 FROM im_thread.thread_tag")
	assertSQLContains(t, sql, "WHERE thread_id = t.id AND contact_id =")
	assertSQLContains(t, sql, "AND tag = ANY(")

	require.Len(t, args, 2)
	assert.Equal(t, selfID, args[0])
	assert.Equal(t, []string{"snoozed", "archived"}, args[1])
}

func TestThreadQuery_WithExcludeTagsFilter_NoOp(t *testing.T) {
	tests := []struct {
		name   string
		selfID uuid.UUID
		tags   []string
	}{
		{name: "nil self", selfID: uuid.Nil, tags: []string{"snoozed"}},
		{name: "no tags", selfID: uuid.New()},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sql, _, err := NewThreadQueryObject().WithExcludeTagsFilter(tt.selfID, tt.tags...).ToSQL()
			require.NoError(t, err)
			assert.NotContains(t, sql, "thread_tag")
		})
	}
}

func TestThreadQuery_TagsAndExcludeTags_Combine(t *testing.T) {
	selfID := uuid.New()

	query := NewThreadQueryObject().
		WithTagsFilter(selfID, "work").
		WithExcludeTagsFilter(selfID, "snoozed")

	sql, args, err := query.ToSQL()
	require.NoError(t, err)

	assertSQLContains(t, sql, "HAVING COUNT(DISTINCT tag) =")
	assertSQLContains(t, sql, "NOT EXISTS (")
	require.Len(t, args, 5)
	assert.Equal(t, []string{"work"}, args[1])
	assert.Equal(t, []string{"snoozed"}, args[4])
}

func TestThreadQuery_WithUnreadFilter_RestrictsToSelfDialogWithUnread(t *testing.T) {
	selfID := uuid.New()

	query := NewThreadQueryObject().WithUnreadFilter(selfID, true)

	sql, args, err := query.ToSQL()
	require.NoError(t, err)

	assertSQLContains(t, sql, "INNER JOIN im_thread.thread_dialog td on td.thread_id = t.id")
	assertSQLContains(t, sql, "td.member_id =")
	assertSQLContains(t, sql, "td.unread_count >")
	assert.Contains(t, argValues(args), selfID.String())
}

func TestThreadQuery_WithUnreadFilter_NoOp(t *testing.T) {
	tests := []struct {
		name   string
		selfID uuid.UUID
		unread bool
	}{
		{name: "unread not requested", selfID: uuid.New(), unread: false},
		{name: "nil self", selfID: uuid.Nil, unread: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sql, _, err := NewThreadQueryObject().WithUnreadFilter(tt.selfID, tt.unread).ToSQL()
			require.NoError(t, err)
			assert.NotContains(t, sql, "unread_count")
		})
	}
}

func TestThreadQuery_WithQueuedFilter_RestrictsToSelfDialogWithQueue(t *testing.T) {
	selfID := uuid.New()

	sql, args, err := NewThreadQueryObject().WithQueuedFilter(selfID, true).ToSQL()
	require.NoError(t, err)

	assertSQLContains(t, sql, "INNER JOIN im_thread.thread_dialog td on td.thread_id = t.id")
	assertSQLContains(t, sql, "td.member_id =")
	assertSQLContains(t, sql, "td.queue_id IS NOT NULL")
	assert.Contains(t, argValues(args), selfID.String())
}

func TestThreadQuery_WithQueuedFilter_NoOp(t *testing.T) {
	tests := []struct {
		name   string
		selfID uuid.UUID
		queued bool
	}{
		{name: "queued not requested", selfID: uuid.New(), queued: false},
		{name: "nil self", selfID: uuid.Nil, queued: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sql, _, err := NewThreadQueryObject().WithQueuedFilter(tt.selfID, tt.queued).ToSQL()
			require.NoError(t, err)
			assert.NotContains(t, sql, "queue_id IS NOT NULL")
		})
	}
}

// The members payload feeds ThreadMember.via (the gate a chat came through, WS-68):
// dropping the key here silently empties the field for Get and Search.
func TestThreadQuery_FullMembersLateral_CarriesVia(t *testing.T) {
	q := NewThreadQueryObject()
	q.EnsureJoins(threadLinkFullMembersLateral)

	sql, _, err := q.ToSQL()
	require.NoError(t, err)

	assertSQLContains(t, sql, "'via', td.via")
}

func TestThreadQuery_WithAnyDialogScope_OneDialogPerThread(t *testing.T) {
	sql, _, err := NewThreadQueryObject().
		WithSubject().
		WithoutDeletedAtFilter().
		WithAnyDialogScope().
		ToSQL()
	require.NoError(t, err)

	assertSQLContains(t, sql, "td.id = ( SELECT d.id FROM im_thread.thread_dialog d WHERE d.thread_id = t.id")
	assertSQLContains(t, sql, "ORDER BY d.is_bot DESC, d.created_at, d.id LIMIT 1")
}

func TestThreadQuery_WithAllMembersFilter(t *testing.T) {
	memberID := uuid.New()

	tests := []struct {
		name      string
		memberIDs []uuid.UUID
		wantSQL   bool
	}{
		{name: "filters by members without the caller", memberIDs: []uuid.UUID{memberID}, wantSQL: true},
		{name: "no members is a no-op", memberIDs: nil, wantSQL: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sql, args, err := NewThreadQueryObject().
				WithAllMembersFilter(tt.memberIDs...).
				ToSQL()
			require.NoError(t, err)

			if !tt.wantSQL {
				assert.NotContains(t, sql, "HAVING")
				assert.Empty(t, args)

				return
			}

			assertSQLContains(t, sql, "HAVING COUNT(DISTINCT member_id) =")
			assert.NotContains(t, stripSpaces(sql), "td.member_id=$")
			assert.Equal(t, []string{memberID.String(), "1"}, argValues(args))
		})
	}
}

func TestThreadQuery_WithAllParticipantsFilter(t *testing.T) {
	tests := []struct {
		name         string
		participants []dto.ContactIdentity
		wantSQL      bool
	}{
		{name: "filters by participants without the caller", participants: []dto.ContactIdentity{{Sub: "sub-1", Iss: "telegram"}}, wantSQL: true},
		{name: "no participants is a no-op", participants: nil, wantSQL: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sql, args, err := NewThreadQueryObject().
				WithAllParticipantsFilter([]int{7}, tt.participants...).
				ToSQL()
			require.NoError(t, err)

			if !tt.wantSQL {
				assert.NotContains(t, sql, "participant_contacts")
				assert.Empty(t, args)

				return
			}

			assertSQLContains(t, sql, "WITH participant_contacts AS (")
			assert.NotContains(t, stripSpaces(sql), "td.member_id=$")
			assert.Equal(t, []string{"7", "telegram", "sub-1"}, argValues(args))
		})
	}
}

func TestThreadQuery_WithOffset_UsesRequestedSize(t *testing.T) {
	tests := []struct {
		name   string
		size   int
		page   int
		limit  string
		offset string
	}{
		{name: "first page", size: 10, page: 1, limit: "LIMIT 11", offset: ""},
		{name: "second page of 10", size: 10, page: 2, limit: "LIMIT 11", offset: "OFFSET 10"},
		{name: "third page of 50", size: 50, page: 3, limit: "LIMIT 51", offset: "OFFSET 100"},
		{name: "default size", size: 0, page: 2, limit: "LIMIT 21", offset: "OFFSET 20"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sql, _, err := NewThreadQueryObject().WithLimit(tt.size).WithOffset(tt.page).ToSQL()
			require.NoError(t, err)
			assertSQLContains(t, sql, tt.limit)

			if tt.offset == "" {
				assert.NotContains(t, sql, "OFFSET")

				return
			}

			assertSQLContains(t, sql, tt.offset)
		})
	}
}
