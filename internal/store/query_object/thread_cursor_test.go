package queryobject

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/model"
)

func strPtr(s string) *string { return &s }

func TestThreadCursor_RoundTrip(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   ThreadCursor
	}{
		{name: "with key", in: ThreadCursor{Sort: "-last_msg_at", Key: strPtr("01a24caf-cf49-7013-aa08-faa4ba50fc67"), ID: uuid.New()}},
		{name: "null key", in: ThreadCursor{Sort: "+source_name", ID: uuid.New()}},
		{name: "timestamp key", in: ThreadCursor{Sort: "+created_at", Key: strPtr("2026-12-06 10:00:00.123456+02"), ID: uuid.New()}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			raw, err := EncodeThreadCursor(tt.in)
			require.NoError(t, err)
			assert.NotContains(t, raw, "+")
			assert.NotContains(t, raw, "/")
			assert.NotContains(t, raw, "=")

			got, err := DecodeThreadCursor(raw)
			require.NoError(t, err)
			assert.Equal(t, tt.in, *got)
		})
	}
}

func TestDecodeThreadCursor_Invalid(t *testing.T) {
	t.Parallel()

	noID, err := EncodeThreadCursor(ThreadCursor{Sort: "-last_msg_at"})
	require.NoError(t, err)

	noSort, err := EncodeThreadCursor(ThreadCursor{ID: uuid.New()})
	require.NoError(t, err)

	for name, raw := range map[string]string{
		"not base64": "%%%",
		"not json":   "bm90LWpzb24",
		"no id":      noID,
		"no sort":    noSort,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := DecodeThreadCursor(raw)
			require.Error(t, err)
			assert.Equal(t, codes.InvalidArgument, errors.Code(err))
		})
	}
}

func TestDecodeThreadCursor_Empty(t *testing.T) {
	t.Parallel()

	got, err := DecodeThreadCursor("")
	require.NoError(t, err)
	assert.Nil(t, got)
}

func TestThreadQuery_WithKeyset_NormalizesSort(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in   string
		want string
	}{
		{in: "", want: DefaultThreadSort},
		{in: "subject", want: "+subject"},
		{in: "-created_at", want: "-created_at"},
		{in: "+members", want: DefaultThreadSort},
		{in: "-unknown", want: DefaultThreadSort},
		{in: "-", want: DefaultThreadSort},
	}

	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.want, NewThreadQueryObject().WithKeyset(tt.in, nil).KeysetSort())
		})
	}
}

func TestThreadQuery_WithKeyset_OrdersByIDTiebreaker(t *testing.T) {
	t.Parallel()

	tests := []struct {
		sort    string
		orderBy string
	}{
		{sort: "", orderBy: "ORDER BY msg.id DESC, t.id DESC"},
		{sort: "+created_at", orderBy: "ORDER BY t.created_at ASC, t.id ASC"},
		{sort: "-source_name", orderBy: "ORDER BY src.name DESC NULLS LAST, t.id DESC"},
		{sort: "-id", orderBy: "ORDER BY t.id DESC"},
	}

	for _, tt := range tests {
		t.Run(tt.sort, func(t *testing.T) {
			t.Parallel()

			sql, _, err := NewThreadQueryObject().WithKeyset(tt.sort, nil).ToSQL()
			require.NoError(t, err)
			assertSQLContains(t, sql, tt.orderBy)
			assert.Equal(t, 1, strings.Count(sql, "t.id DESC")+strings.Count(sql, "t.id ASC"))
			assertSQLContains(t, sql, "::text as sort_key")
			assert.NotContains(t, sql, "WHERE")
		})
	}
}

func TestThreadQuery_WithKeyset_CursorPredicate(t *testing.T) {
	t.Parallel()

	id := uuid.New()

	tests := []struct {
		name      string
		sort      string
		key       *string
		predicate string
		args      []string
	}{
		{
			name:      "desc nulls first with key skips nulls",
			sort:      "-last_msg_at",
			key:       strPtr("k"),
			predicate: "(msg.id < cast($1 as uuid) OR (msg.id = cast($2 as uuid) AND t.id < $3))",
			args:      []string{"k", "k", id.String()},
		},
		{
			name:      "desc nulls first from a null key moves into non-null rows",
			sort:      "-last_msg_at",
			predicate: "(msg.id is not null OR (msg.id is null AND t.id < $1))",
			args:      []string{id.String()},
		},
		{
			name:      "asc nulls last with key keeps nulls",
			sort:      "+created_at",
			key:       strPtr("k"),
			predicate: "(t.created_at > cast($1 as timestamptz) OR (t.created_at = cast($2 as timestamptz) AND t.id > $3) OR t.created_at is null)",
			args:      []string{"k", "k", id.String()},
		},
		{
			name:      "nulls last from a null key stays in nulls",
			sort:      "-source_name",
			predicate: "(src.name is null AND t.id < $1)",
			args:      []string{id.String()},
		},
		{
			name:      "id sort compares id only",
			sort:      "+id",
			key:       strPtr(id.String()),
			predicate: "t.id > $1",
			args:      []string{id.String()},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cur := &ThreadCursor{Sort: tt.sort, Key: tt.key, ID: id}

			sql, args, err := NewThreadQueryObject().WithKeyset(tt.sort, cur).ToSQL()
			require.NoError(t, err)
			assertSQLContains(t, sql, "WHERE "+tt.predicate)
			assert.Equal(t, tt.args, argValues(args))
		})
	}
}

func TestThreadQuery_WithKeyset_ToSQLIsIdempotent(t *testing.T) {
	t.Parallel()

	q := NewThreadQueryObject().WithKeyset("", &ThreadCursor{Sort: DefaultThreadSort, Key: strPtr("k"), ID: uuid.New()})

	_, first, err := q.ToSQL()
	require.NoError(t, err)

	_, second, err := q.ToSQL()
	require.NoError(t, err)

	assert.Len(t, second, len(first))
}

func TestThreadQuery_NextCursor(t *testing.T) {
	t.Parallel()

	last := &model.Thread{ID: uuid.New(), SortKey: strPtr("2026-12-06 10:00:00+00")}

	raw, err := NewThreadQueryObject().WithKeyset("+created_at", nil).NextCursor(last)
	require.NoError(t, err)

	got, err := DecodeThreadCursor(raw)
	require.NoError(t, err)
	assert.Equal(t, ThreadCursor{Sort: "+created_at", Key: last.SortKey, ID: last.ID}, *got)

	raw, err = NewThreadQueryObject().NextCursor(last)
	require.NoError(t, err)
	assert.Empty(t, raw)
}
