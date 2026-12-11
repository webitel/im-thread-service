package queryobject

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	sq "github.com/Masterminds/squirrel"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/service/dto"
)

func TestSelectMessageFields_ReplyAudit(t *testing.T) {
	t.Parallel()

	caller := uuid.MustParse("33333333-3333-3333-3333-333333333333")

	tests := []struct {
		name        string
		fields      []string
		visibleTo   uuid.UUID
		wantAudit   bool
		wantColumns string
		wantArgs    []any
	}{
		{
			name:        "no caller keeps the masked column",
			fields:      []string{"id", "reply_to"},
			visibleTo:   uuid.Nil,
			wantColumns: "id, reply_to",
		},
		{
			name:      "caller gets the audit column behind a role and kind check",
			fields:    []string{"id", "reply_to"},
			visibleTo: caller,
			wantAudit: true,
			wantArgs:  []any{caller, 2, 1},
		},
		{
			name:        "fields without reply_to are untouched",
			fields:      []string{"id", "body"},
			visibleTo:   caller,
			wantColumns: "id, body",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			base := sq.StatementBuilder.PlaceholderFormat(sq.Dollar).Select().From(MessageHistoryView)

			sql, args, err := selectMessageFields(base, tt.fields, tt.visibleTo).ToSql()
			require.NoError(t, err)

			assert.Equal(t, tt.wantArgs, args)

			if !tt.wantAudit {
				assert.Equal(t, normalizeSQL("SELECT "+tt.wantColumns+" FROM "+MessageHistoryView), normalizeSQL(sql))

				return
			}

			assert.Contains(t, sql, CompactSQL(
				`case when exists ( select 1 from `+ThreadDialogTable+` priv
					join `+ThreadTable+` thr on thr.id = priv.thread_id
					where priv.thread_id = v_messages.thread_id
					and priv.domain_id = v_messages.domain_id
					and priv.member_id = $1::uuid
					and priv.deleted_at is null
					and priv.thread_role >= $2
					and thr.kind <> $3
				) then v_messages.reply_to_audit else v_messages.reply_to end as reply_to`,
			))
		})
	}
}

func TestMessageHistoryQuery_WithFields_RejectsAuditColumn(t *testing.T) {
	t.Parallel()

	caller := uuid.MustParse("33333333-3333-3333-3333-333333333333")
	thread := uuid.MustParse("11111111-1111-1111-1111-111111111111")

	sql, _, err := NewMessageHistoryQuery().
		WithFields([]string{"id", "reply_to_audit"}).
		WithCallerLimitation(caller, uuid.UUIDs{thread}).
		ToSQL()

	require.NoError(t, err)
	assert.False(t, strings.Contains(sql, "reply_to_audit"))
}

const wantSystemAllowListPredicate = "(type <> $1 OR EXISTS (select 1 from im_message.system_messages sm where sm.message_id = id and sm.type = any($2)))"

func TestMessageHistoryQuery_WithSystemMessageAllowList(t *testing.T) {
	t.Parallel()

	noOpSQL, noOpArgs, err := NewMessageHistoryQuery().ToSQL()
	require.NoError(t, err)

	tests := []struct {
		name         string
		allowedTypes []string
		wantNoOp     bool
		wantArgs     []any
	}{
		{
			name:         "nil is not restricted: byte-for-byte identical to not calling the method",
			allowedTypes: nil,
			wantNoOp:     true,
		},
		{
			name:         "non-nil empty blocks all system messages, using the same predicate as the non-empty case",
			allowedTypes: []string{},
			wantArgs:     []any{int(4), []string{}}, // model.MessageTypeSystem; empty (non-nil) allow-list
		},
		{
			name:         "non-empty allow-list restricts to the given subtypes",
			allowedTypes: []string{"user_joined", "user_left"},
			wantArgs:     []any{int(4), []string{"user_joined", "user_left"}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			sql, args, err := NewMessageHistoryQuery().
				WithSystemMessageAllowList(tt.allowedTypes).
				ToSQL()
			require.NoError(t, err)

			if tt.wantNoOp {
				assert.Equal(t, noOpSQL, sql)
				assert.Equal(t, noOpArgs, args)

				return
			}

			assertSQLContains(t, sql, wantSystemAllowListPredicate)
			assert.Equal(t, tt.wantArgs, args)
		})
	}
}

func TestMessageHistoryQuery_WithSystemMessageAllowList_ComposesWithTypeFilter(t *testing.T) {
	t.Parallel()

	sql, args, err := NewMessageHistoryQuery().
		WithTypeFilter(1, 2).
		WithSystemMessageAllowList([]string{"user_joined"}).
		ToSQL()

	require.NoError(t, err)
	// Both predicates should be present, AND-combined.
	assertSQLContains(t, sql, "type IN ($1,$2)")
	assertSQLContains(t, sql, "(type <> $3 OR EXISTS (select 1 from im_message.system_messages sm where sm.message_id = id and sm.type = any($4)))")

	require.Len(t, args, 4)
	assert.Equal(t, 1, args[0])
	assert.Equal(t, 2, args[1])
	assert.Equal(t, int(4), args[2]) // model.MessageTypeSystem, from WithSystemMessageAllowList
	assert.Equal(t, []string{"user_joined"}, args[3])
}

func TestMessageHistoryQuery_WithCallerLimitation_AllowsActivePreview(t *testing.T) {
	t.Parallel()

	caller := uuid.MustParse("33333333-3333-3333-3333-333333333333")
	thread := uuid.MustParse("11111111-1111-1111-1111-111111111111")

	sql, _, err := NewMessageHistoryQuery().
		WithCallerLimitation(caller, uuid.UUIDs{thread}).
		ToSQL()

	require.NoError(t, err)

	// Check that the SQL contains the thread_preview branch with all required conditions
	assertSQLContains(t, sql, "from im_thread.thread_preview pv")
	assertSQLContains(t, sql, "pv.revoked_at is null")
	assertSQLContains(t, sql, "pv.expires_at > now()")
	// Also verify it includes the thread_dialog branch
	assertSQLContains(t, sql, "from im_thread.thread_dialog acl")
}

func TestMessageHistoryQuery_WithCallerLimitation_NoPreviewWhenNilCaller(t *testing.T) {
	t.Parallel()

	thread := uuid.MustParse("11111111-1111-1111-1111-111111111111")

	sql, _, err := NewMessageHistoryQuery().
		WithCallerLimitation(uuid.Nil, uuid.UUIDs{thread}).
		ToSQL()

	require.NoError(t, err)

	// When caller is nil, the method returns early, so no thread_preview clause should be added
	assert.False(t, strings.Contains(sql, "thread_preview"))
}

func messageID(n int) uuid.UUID {
	return uuid.MustParse(fmt.Sprintf("00000000-0000-0000-0000-%012d", n))
}

func aroundQuery(t *testing.T, anchor, size int) *MessageHistoryQuery {
	t.Helper()

	return NewMessageHistoryQuery().
		WithFields([]string{"body"}).
		WithCursor(&dto.HistoryMessageCursor{ID: messageID(anchor), Direction: true, Around: true}).
		WithThreadIDsFilter(uuid.MustParse("11111111-1111-1111-1111-111111111111")).
		WithLimit(size)
}

func TestMessageHistoryQuery_Around_SQL(t *testing.T) {
	t.Parallel()

	sql, args, err := aroundQuery(t, 50, 10).ToSQL()
	require.NoError(t, err)

	merged := func(n int) string {
		return "thread_id=any(array(with recursive merged(id)as(select unnest($" + strconv.Itoa(n) + "::uuid[])union" +
			" select m.absorbed_thread_id from " + ThreadMergeTable + " m join merged on m.survivor_thread_id=merged.id)" +
			"select id from merged))"
	}

	assert.Equal(t, normalizeSQL(
		"(SELECT body, id FROM "+MessageHistoryView+" WHERE "+merged(1)+" AND ((id <= $2)) ORDER BY id DESC LIMIT 6)"+
			" UNION ALL "+
			"(SELECT body, id FROM "+MessageHistoryView+" WHERE "+merged(3)+" AND ((id > $4)) ORDER BY id ASC LIMIT 6)"+
			" ORDER BY id DESC",
	), normalizeSQL(sql))
	assert.Equal(t, []any{
		[]uuid.UUID{uuid.MustParse("11111111-1111-1111-1111-111111111111")},
		messageID(50),
		[]uuid.UUID{uuid.MustParse("11111111-1111-1111-1111-111111111111")},
		messageID(50),
	}, args)
}

func TestMessageHistoryQuery_Around_PageInfo(t *testing.T) {
	t.Parallel()

	q := aroundQuery(t, 50, 4)
	_, _, err := q.ToSQL()
	require.NoError(t, err)

	rows := make([]*model.Message, 0, 6)
	for _, n := range []int{53, 52, 51, 50, 49, 48} {
		rows = append(rows, &model.Message{ID: messageID(n)})
	}

	info, err := q.BuildPageInfo(&rows, func(m *model.Message) (MessageHistoryCursor, error) {
		return MessageHistoryCursor{ID: m.ID}, nil
	})
	require.NoError(t, err)

	got := make([]uuid.UUID, 0, len(rows))
	for _, m := range rows {
		got = append(got, m.ID)
	}

	assert.Equal(t, []uuid.UUID{messageID(52), messageID(51), messageID(50), messageID(49)}, got)
	assert.True(t, info.HasPrevPage)
	assert.True(t, info.HasNextPage)
	assert.Equal(t, messageID(52), info.PrevCursor.ID)
	assert.Equal(t, messageID(49), info.NextCursor.ID)
}

func TestMessageHistoryQuery_Around_NilCursorFallsBackToKeyset(t *testing.T) {
	t.Parallel()

	q := NewMessageHistoryQuery().
		WithFields([]string{"body"}).
		WithCursor(&dto.HistoryMessageCursor{ID: uuid.Nil, Around: true}).
		WithLimit(10)

	sql, _, err := q.ToSQL()
	require.NoError(t, err)

	assert.NotContains(t, sql, "UNION")
	assert.Equal(t, DirectionAfter, q.paginatorCfg.Direction)
}

func TestMessageHistoryQuery_Around_SelectsID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		fields      []string
		wantColumns string
	}{
		{name: "adds id when it is not requested", fields: []string{"body"}, wantColumns: "SELECT body, id FROM"},
		{name: "keeps a requested id once", fields: []string{"id", "body"}, wantColumns: "SELECT id, body FROM"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			sql, _, err := NewMessageHistoryQuery().
				WithFields(tt.fields).
				WithCursor(&dto.HistoryMessageCursor{ID: messageID(50), Around: true}).
				ToSQL()
			require.NoError(t, err)

			assert.Equal(t, 2, strings.Count(sql, tt.wantColumns))
		})
	}
}

func TestMessageHistoryQuery_Around_PlaceholdersWithAllFilters(t *testing.T) {
	t.Parallel()

	var (
		caller = uuid.MustParse("33333333-3333-3333-3333-333333333333")
		thread = uuid.MustParse("11111111-1111-1111-1111-111111111111")
	)

	sql, args, err := NewMessageHistoryQuery().
		WithFields([]string{"id", "reply_to"}).
		WithCursor(&dto.HistoryMessageCursor{ID: messageID(50), Around: true}).
		WithThreadIDsFilter(thread).
		WithCallerLimitation(caller, uuid.UUIDs{thread}).
		WithTypeFilter(1, 4).
		WithSystemMessageAllowList([]string{"user_joined"}).
		WithLimit(10).
		ToSQL()
	require.NoError(t, err)

	branch := []any{caller, 2, 1, []uuid.UUID{thread}, uuid.UUIDs{thread}, caller, uuid.UUIDs{thread}, caller, 1, 4, 4, []string{"user_joined"}, messageID(50)}

	assert.Equal(t, append(append([]any{}, branch...), branch...), args)

	placeholders := regexp.MustCompile(`\$(\d+)`).FindAllStringSubmatch(sql, -1)
	require.Len(t, placeholders, len(args))

	for i, p := range placeholders {
		assert.Equal(t, strconv.Itoa(i+1), p[1])
	}
}

func TestMessageHistoryQuery_Around_LimitSetAfterCursor(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		size      int
		wantLimit string
	}{
		{name: "explicit size", size: 4, wantLimit: "LIMIT 3"},
		{name: "default size", size: 0, wantLimit: "LIMIT 11"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			sql, _, err := NewMessageHistoryQuery().
				WithCursor(&dto.HistoryMessageCursor{ID: messageID(50), Around: true}).
				WithLimit(tt.size).
				ToSQL()
			require.NoError(t, err)

			assert.Equal(t, 2, strings.Count(sql, tt.wantLimit))
		})
	}
}

func TestSelectMessageFields_Failures(t *testing.T) {
	t.Parallel()

	base := sq.StatementBuilder.PlaceholderFormat(sq.Dollar).Select().From(MessageHistoryView)

	sql, args, err := selectMessageFields(base, []string{"id", "failures"}, uuid.Nil).ToSql()
	require.NoError(t, err)

	assert.Empty(t, args)
	assert.Contains(t, sql, CompactSQL("from "+MessageErrorsTable+" e where e.message_id = v_messages.id"))
	assert.Contains(t, sql, CompactSQL(") as failures"))
}

func TestWithFields_DefaultsIncludeFailures(t *testing.T) {
	t.Parallel()

	assert.Contains(t, NewMessageHistoryQuery().WithFields(nil).fields, "failures")
}

func TestMessageHistoryQuery_WithConversationFilter(t *testing.T) {
	t.Parallel()

	threadID := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	conversationID := uuid.MustParse("22222222-2222-2222-2222-222222222222")

	tests := []struct {
		name           string
		conversationID uuid.UUID
		wantFilter     bool
	}{
		{name: "conversation keeps only its messages", conversationID: conversationID, wantFilter: true},
		{name: "no conversation reads the whole thread", conversationID: uuid.Nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			sql, args, err := NewMessageHistoryQuery().
				WithFields([]string{"id", "conversation_id"}).
				WithThreadIDsFilter(threadID).
				WithConversationFilter(tt.conversationID).
				ToSQL()
			require.NoError(t, err)

			assert.Contains(t, sql, "SELECT id, conversation_id FROM")
			assert.Equal(t, tt.wantFilter, strings.Contains(sql, "conversation_id = $"))
			assert.Equal(t, tt.wantFilter, slices.Contains(args, any(tt.conversationID.String())))
		})
	}
}

func TestMessageHistoryQuery_DefaultFieldsCarryConversation(t *testing.T) {
	t.Parallel()

	sql, _, err := NewMessageHistoryQuery().ToSQL()
	require.NoError(t, err)
	assert.Contains(t, sql, "conversation_id")
}
