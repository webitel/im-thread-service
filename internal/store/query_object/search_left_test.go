package queryobject

import (
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/webitel/im-thread-service/internal/domain/model"
)

// TestSearchLeftQuery_WithTagsFilter_MatchesSubsetOfThreadsTags mirrors
// TestThreadQuery_WithTagsFilter_MatchesSubsetOfThreadsTags: a thread with more tags than were
// searched for must still match, as long as it carries every searched tag.
func TestSearchLeftQuery_WithTagsFilter_MatchesSubsetOfThreadsTags(t *testing.T) {
	memberID := uuid.New()

	query := NewSearchLeftQueryObject(memberID).WithTagsFilter(memberID, "work")

	sql, args, err := query.ToSQL()
	require.NoError(t, err)

	assertSQLContains(t, sql, "t.id IN (")
	assertSQLContains(t, sql, "SELECT thread_id FROM im_thread.thread_tag")
	assertSQLContains(t, sql, "WHERE contact_id =")
	assertSQLContains(t, sql, "AND tag = ANY(")
	assertSQLContains(t, sql, "GROUP BY thread_id")
	assertSQLContains(t, sql, "HAVING COUNT(DISTINCT tag) =")

	// args: [0] is the membership_periods CTE's memberID, appended after that are the tags filter's own.
	require.GreaterOrEqual(t, len(args), 4)
	values := argValues(args)
	assert.Contains(t, values, "[work]")
	assert.Equal(t, "1", values[len(values)-1]) // HAVING compares against len(searched tags), not the thread's tag count
}

func TestSearchLeftQuery_WithTagsFilter_NilMember_NoOp(t *testing.T) {
	query := NewSearchLeftQueryObject(uuid.New()).WithTagsFilter(uuid.Nil, "work")

	sql, _, err := query.ToSQL()
	require.NoError(t, err)
	assert.NotContains(t, sql, "thread_tag")
}

func TestSearchLeftQuery_WithTagsFilter_NoTags_NoOp(t *testing.T) {
	query := NewSearchLeftQueryObject(uuid.New()).WithTagsFilter(uuid.New())

	sql, _, err := query.ToSQL()
	require.NoError(t, err)
	assert.NotContains(t, sql, "thread_tag")
}

func TestSearchLeftQuery_Defaults_IncludeSourceAndQueue(t *testing.T) {
	sql, _, err := NewSearchLeftQueryObject(uuid.New()).ToSQL()
	require.NoError(t, err)

	assertSQLContains(t, sql, "as source")
	assertSQLContains(t, sql, "as queue")
	assertSQLContains(t, sql, "im_thread.source_ref src on src.gate_id = srcv.gate_id")
	assertSQLContains(t, sql, "qr.queue_id = lm.queue_id and qr.deleted = false")
}

func TestSearchLeftQuery_CTESelectsQueueID(t *testing.T) {
	sql, _, err := NewSearchLeftQueryObject(uuid.New()).ToSQL()
	require.NoError(t, err)

	assertSQLContains(t, sql, "deleted_at AS left_at, queue_id")
}

func TestSearchLeftQuery_Source_JoinsSourceRef(t *testing.T) {
	sql, _, err := NewSearchLeftQueryObject(uuid.New()).
		WithFields([]string{"id", "source"}).
		ToSQL()
	require.NoError(t, err)

	assertSQLContains(t, sql, "from im_thread.thread_dialog sd")
	assertSQLContains(t, sql, "jsonb_build_object('id', srcv.gate_id, 'name', coalesce(src.name, '')")
	assert.NotContains(t, sql, "queue_ref")
}

func TestSearchLeftQuery_Queue_FromMembershipPeriod(t *testing.T) {
	sql, _, err := NewSearchLeftQueryObject(uuid.New()).
		WithFields([]string{"id", "queue"}).
		ToSQL()
	require.NoError(t, err)

	assertSQLContains(t, sql, "LEFT JOIN im_thread.queue_ref qr on qr.domain_id = t.domain_id and qr.queue_id = lm.queue_id and qr.deleted = false")
	assertSQLContains(t, sql, "case when qr.queue_id is null then null")
	assert.NotContains(t, sql, "'name', '')")
	assert.NotContains(t, sql, "source_ref")
}

func TestSearchLeftQuery_WithoutSourceAndQueue_NoRefJoins(t *testing.T) {
	sql, _, err := NewSearchLeftQueryObject(uuid.New()).
		WithFields([]string{"id", "subject"}).
		ToSQL()
	require.NoError(t, err)

	assert.NotContains(t, sql, "source_ref")
	assert.NotContains(t, sql, "queue_ref")
}

func TestSearchLeftQuery_SortQueueNameNullsLast(t *testing.T) {
	sql, _, err := NewSearchLeftQueryObject(uuid.New()).
		WithFields([]string{"id"}).
		WithSort("-queue_name").
		ToSQL()
	require.NoError(t, err)

	assertSQLContains(t, sql, "ORDER BY qr.name DESC NULLS LAST")
	assertSQLContains(t, sql, "im_thread.queue_ref qr")
	assert.NotContains(t, sql, "lm.left_at DESC")
}

func TestSearchLeftQuery_SortSourceNameNullsLast(t *testing.T) {
	sql, _, err := NewSearchLeftQueryObject(uuid.New()).
		WithFields([]string{"id"}).
		WithSort("+source_name").
		ToSQL()
	require.NoError(t, err)

	assertSQLContains(t, sql, "ORDER BY src.name ASC NULLS LAST")
}

func TestSearchLeftQuery_SortOnlyFields_NotSelected(t *testing.T) {
	sql, _, err := NewSearchLeftQueryObject(uuid.New()).
		WithFields([]string{"id", "source_name", "queue_name"}).
		ToSQL()
	require.NoError(t, err)

	assert.NotContains(t, sql, "as source_name")
	assert.NotContains(t, sql, "as queue_name")
	assertSQLContains(t, sql, "lm.id as id")
}

// Deleted messages, including originals replaced by a retry, must not become the
// left thread's preview, matching the active thread list.
func TestSearchLeftQuery_LastMessage_SkipsDeleted(t *testing.T) {
	sql, _, err := NewSearchLeftQueryObject(uuid.New()).
		WithFields([]string{"id", "last_msg"}).
		ToSQL()
	require.NoError(t, err)

	assertSQLContains(t, sql, "m.deleted_at is null and m.created_at between lm.joined_at and lm.left_at")
}

func TestSearchLeftQuery_LastMessage_PrefersNonSystem(t *testing.T) {
	sql, _, err := NewSearchLeftQueryObject(uuid.New()).
		WithFields([]string{"id", "last_msg"}).
		ToSQL()
	require.NoError(t, err)

	assertSQLContains(t, sql, fmt.Sprintf("order by (m.type = %d), m.created_at desc", model.MessageTypeSystem))
}

func TestSearchLeftQuery_Members_OverlapPeriod(t *testing.T) {
	sql, _, err := NewSearchLeftQueryObject(uuid.New()).
		WithFields([]string{"id", "members"}).
		ToSQL()
	require.NoError(t, err)

	assertSQLContains(t, sql, "td_src.created_at <= lm.left_at")
	assertSQLContains(t, sql, "(td_src.deleted_at is null or td_src.deleted_at >= lm.joined_at)")
	assert.NotContains(t, sql, "msg_m.sender_id")
}

func TestSearchLeftQuery_WithIDsFilter_FiltersByThreadID(t *testing.T) {
	ids := []uuid.UUID{uuid.New(), uuid.New()}

	sql, args, err := NewSearchLeftQueryObject(uuid.New()).WithIDsFilter(ids...).ToSQL()
	require.NoError(t, err)

	assertSQLContains(t, sql, "t.id IN (")
	assert.NotContains(t, stripSpaces(sql), stripSpaces("lm.id IN ("))

	values := argValues(args)
	assert.Contains(t, values, ids[0].String())
	assert.Contains(t, values, ids[1].String())
}

func TestSearchLeftQuery_WithIDsFilter_Empty_NoOp(t *testing.T) {
	sql, _, err := NewSearchLeftQueryObject(uuid.New()).WithIDsFilter().ToSQL()
	require.NoError(t, err)
	assert.NotContains(t, stripSpaces(sql), stripSpaces("t.id IN ("))
}

func TestSearchLeftQuery_Subject_ComputedFromOwnDirectTitle(t *testing.T) {
	t.Parallel()

	sql, _, err := NewSearchLeftQueryObject(uuid.New()).
		WithFields([]string{"id", "subject"}).
		ToSQL()
	require.NoError(t, err)

	assertSQLContains(t, sql, "im_thread.direct_settings ds on ds.thread_dialog_id = lm.id")
	assertSQLContains(t, sql, "coalesce(case when t.kind = 1 then ds.title else t.subject end, '') as subject")
}

func TestSearchLeftQuery_WithSearchFilter(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		term      string
		wantMatch bool
	}{
		{name: "matches name", term: "john_1%", wantMatch: true},
		{name: "empty is no-op", term: ""},
		{name: "invalid utf8 is no-op", term: "\xff"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			sql, args, err := NewSearchLeftQueryObject(uuid.New()).
				WithFields([]string{"id"}).
				WithSearchFilter(tt.term).
				ToSQL()
			require.NoError(t, err)

			if !tt.wantMatch {
				assert.NotContains(t, sql, "ilike")
				assert.NotContains(t, sql, "direct_settings")

				return
			}

			assertSQLContains(t, sql, "coalesce(case when t.kind = 1 then ds.title else t.subject end, '') ilike $2")
			assertSQLContains(t, sql, "ds.thread_dialog_id = lm.id")
			assert.Contains(t, argValues(args), `%john\_1\%%`)
		})
	}
}

func TestSearchLeftQuery_Sort(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		sort    string
		wantSQL string
	}{
		{name: "default ended desc", wantSQL: "ORDER BY lm.left_at DESC, lm.id ASC"},
		{name: "duration", sort: "-duration", wantSQL: "ORDER BY (lm.left_at - lm.joined_at) DESC, lm.id ASC"},
		{name: "started", sort: "+created_at", wantSQL: "ORDER BY lm.joined_at ASC, lm.id ASC"},
		{name: "ended", sort: "+updated_at", wantSQL: "ORDER BY lm.left_at ASC, lm.id ASC"},
		{name: "name", sort: "+subject", wantSQL: "ORDER BY coalesce(case when t.kind = 1 then ds.title else t.subject end, '') ASC, lm.id ASC"},
		{name: "queue", sort: "-queue_name", wantSQL: "ORDER BY qr.name DESC NULLS LAST, lm.id ASC"},
		{name: "counterpart", sort: "+counterpart_name", wantSQL: "ORDER BY cp.name ASC NULLS LAST, lm.id ASC"},
		{name: "source", sort: "+source_name", wantSQL: "ORDER BY src.name ASC NULLS LAST, lm.id ASC"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			sql, _, err := NewSearchLeftQueryObject(uuid.New()).
				WithFields([]string{"id"}).
				WithSort(tt.sort).
				ToSQL()
			require.NoError(t, err)

			assertSQLContains(t, sql, tt.wantSQL)
			assert.NotContains(t, sql, "as duration")
		})
	}
}

func TestSearchLeftQuery_WithSort_PrefixOptional(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		sort string
		want string
	}{
		{name: "ascending", sort: "+source_name", want: "src.name ASC NULLS LAST"},
		{name: "plus decoded as space", sort: " source_name", want: "src.name ASC NULLS LAST"},
		{name: "unsigned", sort: "source_name", want: "src.name ASC NULLS LAST"},
		{name: "descending", sort: "-source_name", want: "src.name DESC NULLS LAST"},
		{name: "unsigned sort-only", sort: "duration", want: "(lm.left_at - lm.joined_at) ASC"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			sql, _, err := NewSearchLeftQueryObject(uuid.New()).WithSort(tt.sort).ToSQL()
			require.NoError(t, err)

			assertSQLContains(t, sql, "ORDER BY "+tt.want)
			assert.NotContains(t, sql, "lm.left_at DESC")
		})
	}
}

func TestSearchLeftQuery_LastMessage_CarriesAttachments(t *testing.T) {
	t.Parallel()

	sql, _, err := NewSearchLeftQueryObject(uuid.New()).
		WithFields([]string{"id", "last_msg"}).
		ToSQL()
	require.NoError(t, err)

	assert.Contains(t, sql, "im_message.message_documents")
	assert.Contains(t, sql, "im_message.message_images")
}

func TestSearchLeftQuery_CounterpartName_BoundToPeriod(t *testing.T) {
	t.Parallel()

	member := uuid.New()

	sql, _, err := NewSearchLeftQueryObject(member).
		WithFields([]string{"id"}).
		WithSort("-counterpart_name").
		ToSQL()
	require.NoError(t, err)

	assertSQLContains(t, sql, "d.created_at <= lm.left_at and (d.deleted_at is null or d.deleted_at >= lm.joined_at)")
	assertSQLContains(t, sql, "d.member_id <> '"+member.String()+"'::uuid")
	assertSQLContains(t, sql, "ORDER BY cp.name DESC NULLS LAST, lm.id ASC")
	assert.NotContains(t, sql, "as counterpart_name")
}

func TestSearchLeftQuery_WithCounterpartsSearchFilter(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		term      string
		wantMatch bool
	}{
		{name: "matches counterparts", term: "john_1%", wantMatch: true},
		{name: "empty is no-op", term: ""},
		{name: "invalid utf8 is no-op", term: "\xff"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			member := uuid.New()

			sql, args, err := NewSearchLeftQueryObject(member).
				WithFields([]string{"id"}).
				WithCounterpartsSearchFilter(tt.term).
				ToSQL()
			require.NoError(t, err)

			if !tt.wantMatch {
				assert.NotContains(t, sql, "ilike")

				return
			}

			assertSQLContains(t, sql, "member.created_at <= lm.left_at and (member.deleted_at is null or member.deleted_at >= lm.joined_at)")
			assertSQLContains(t, sql, "member.member_id <> '"+member.String()+"'::uuid")
			assert.NotContains(t, sql, "t.subject")
			assert.Contains(t, argValues(args), `%john\_1\%%`)
		})
	}
}
