package queryobject

import (
	"fmt"
	"strconv"
	"time"

	"github.com/Masterminds/squirrel"
	"github.com/google/uuid"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/model"
)

const DefaultThreadSort = "-last_msg_at"

const threadSortKeyColumn = "sort_key"

var keysetTimestampLayouts = []string{
	"2006-01-02 15:04:05.999999999-07",
	"2006-01-02 15:04:05.999999999-07:00",
}

type threadKeyset struct {
	sort    string
	cursor  *model.Cursor
	applied bool
}

func (q *threadQueryObject) WithKeyset(sort string, cursor *model.Cursor) *threadQueryObject {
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

func (q *threadQueryObject) NextCursor(last *model.Thread) *model.Cursor {
	if q.keyset == nil || last == nil {
		return nil
	}

	return &model.Cursor{ID: last.ID, Value: last.SortKey}
}

func (q *threadQueryObject) ValidateKeyset() error {
	if q.keyset == nil || q.keyset.cursor == nil || q.keyset.cursor.Value == nil {
		return nil
	}

	meta := q.FieldsMetadata()[q.keyset.sort[1:]]
	if validKeysetValue(meta.keyType, *q.keyset.cursor.Value) {
		return nil
	}

	return errors.InvalidArgument(
		"cursor value does not match sort",
		errors.WithID("queryobject.thread_cursor.value"),
		errors.WithValue("sort", q.keyset.sort),
	)
}

func validKeysetValue(keyType, value string) bool {
	var err error

	switch keyType {
	case "uuid":
		_, err = uuid.Parse(value)
	case "bigint":
		_, err = strconv.ParseInt(value, 10, 64)
	case "smallint":
		_, err = strconv.ParseInt(value, 10, 16)
	case "timestamptz":
		for _, layout := range keysetTimestampLayouts {
			if _, err = time.Parse(layout, value); err == nil {
				break
			}
		}
	}

	return err == nil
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

func threadKeysetPredicate(meta fieldMetadata, desc bool, cur *model.Cursor) squirrel.Sqlizer {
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

	if cur.Value == nil {
		if nullsFirst {
			return squirrel.Or{squirrel.Expr(expr + " is not null"), squirrel.And{isNull, idAfter}}
		}

		return squirrel.And{isNull, idAfter}
	}

	keyArg := fmt.Sprintf("cast(? as %s)", meta.keyType)

	pred := squirrel.Or{
		squirrel.Expr(fmt.Sprintf("%s %s %s", expr, op, keyArg), *cur.Value),
		squirrel.And{squirrel.Expr(fmt.Sprintf("%s = %s", expr, keyArg), *cur.Value), idAfter},
	}

	if !nullsFirst {
		pred = append(pred, isNull)
	}

	return pred
}
