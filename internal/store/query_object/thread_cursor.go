package queryobject

import (
	"encoding/base64"
	"encoding/json"
	"fmt"

	"github.com/Masterminds/squirrel"
	"github.com/google/uuid"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/model"
)

const DefaultThreadSort = "-last_msg_at"

const threadSortKeyColumn = "sort_key"

type ThreadCursor struct {
	Sort string    `json:"s"`
	Key  *string   `json:"k,omitempty"`
	ID   uuid.UUID `json:"id"`
}

func EncodeThreadCursor(c ThreadCursor) (string, error) {
	b, err := json.Marshal(c)
	if err != nil {
		return "", fmt.Errorf("encode thread cursor: %w", err)
	}

	return base64.RawURLEncoding.EncodeToString(b), nil
}

func DecodeThreadCursor(raw string) (*ThreadCursor, error) {
	if raw == "" {
		return nil, nil //nolint:nilnil // no cursor means the first page
	}

	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return nil, invalidThreadCursor(err)
	}

	var c ThreadCursor
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, invalidThreadCursor(err)
	}

	if c.Sort == "" || c.ID == uuid.Nil {
		return nil, invalidThreadCursor(nil)
	}

	return &c, nil
}

func invalidThreadCursor(cause error) error {
	return errors.InvalidArgument("invalid cursor", errors.WithCause(cause), errors.WithID("queryobject.thread_cursor.decode"))
}

type threadKeyset struct {
	sort    string
	cursor  *ThreadCursor
	applied bool
}

func (q *threadQueryObject) WithKeyset(sort string, cursor *ThreadCursor) *threadQueryObject {
	sort = q.normalizeKeysetSort(sort)

	q.keyset = &threadKeyset{sort: sort, cursor: cursor}

	if sort[1:] == "id" {
		return q.WithSort(sort)
	}

	return q.WithSort(sort, sort[:1]+"id")
}

func (q *threadQueryObject) KeysetSort() string {
	if q.keyset == nil {
		return ""
	}

	return q.keyset.sort
}

func (q *threadQueryObject) NextCursor(last *model.Thread) (string, error) {
	if q.keyset == nil || last == nil {
		return "", nil
	}

	return EncodeThreadCursor(ThreadCursor{Sort: q.keyset.sort, Key: last.SortKey, ID: last.ID})
}

func (q *threadQueryObject) normalizeKeysetSort(sort string) string {
	if sort != "" && sort[0] != '+' && sort[0] != '-' {
		sort = "+" + sort
	}

	if len(sort) < 2 {
		return DefaultThreadSort
	}

	meta, ok := q.FieldsMetadata()[sort[1:]]
	if !ok || !meta.sortable || meta.keyType == "" {
		return DefaultThreadSort
	}

	return sort
}

func (q *threadQueryObject) ToSQL() (string, []any, error) {
	q.applyKeyset()

	return q.baseQueryObject.ToSQL()
}

func (q *threadQueryObject) applyKeyset() {
	if q.keyset == nil || q.keyset.applied {
		return
	}

	q.keyset.applied = true

	meta := q.FieldsMetadata()[q.keyset.sort[1:]]
	q.EnsureJoins(meta.requiresJoin)

	q.builder = q.builder.Column(fmt.Sprintf("(%s)::text as %s", meta.sqlExpr, threadSortKeyColumn))

	if q.keyset.cursor != nil {
		q.builder = q.builder.Where(threadKeysetPredicate(meta, q.keyset.sort[0] == '-', q.keyset.cursor))
	}
}

func threadKeysetPredicate(meta fieldMetadata, desc bool, cur *ThreadCursor) squirrel.Sqlizer {
	op := ">"
	if desc {
		op = "<"
	}

	idAfter := squirrel.Expr(fmt.Sprintf("t.id %s ?", op), cur.ID)

	if meta.sqlExpr == "t.id" {
		return idAfter
	}

	var (
		expr       = meta.sqlExpr
		nullsFirst = desc && !meta.nullsLast
		isNull     = squirrel.Expr(expr + " is null")
	)

	if cur.Key == nil {
		if nullsFirst {
			return squirrel.Or{squirrel.Expr(expr + " is not null"), squirrel.And{isNull, idAfter}}
		}

		return squirrel.And{isNull, idAfter}
	}

	keyArg := fmt.Sprintf("cast(? as %s)", meta.keyType)

	pred := squirrel.Or{
		squirrel.Expr(fmt.Sprintf("%s %s %s", expr, op, keyArg), *cur.Key),
		squirrel.And{squirrel.Expr(fmt.Sprintf("%s = %s", expr, keyArg), *cur.Key), idAfter},
	}

	if !nullsFirst {
		pred = append(pred, isNull)
	}

	return pred
}
