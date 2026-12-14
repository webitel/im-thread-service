package postgres

import (
	"github.com/google/uuid"
	"github.com/huandu/go-sqlbuilder"

	"github.com/webitel/im-thread-service/internal/domain/model"
)

const (
	maxLimit     = 100
	limitDefault = 20
)

const (
	defaultColTag = "default"
)

func applyLimit(sb *sqlbuilder.SelectBuilder, limitVal int) {
	if limitVal > maxLimit {
		limitVal = maxLimit
	}

	if limitVal <= 0 {
		limitVal = limitDefault
	}

	sb.Limit(limitVal + 1)
}

func applyOffset(sb *sqlbuilder.SelectBuilder, page, limit int) {
	if page > 1 {
		offset := (page - 1) * limit
		sb.Offset(offset)
	}
}

func buildPage[T any](items []T, limit int) model.Page[T] {
	if limit <= 0 {
		limit = limitDefault
	}

	if limit > maxLimit {
		limit = maxLimit
	}

	hasNext := len(items) > limit
	if hasNext {
		items = items[:limit]
	}

	return model.Page[T]{
		Items:   items,
		HasNext: hasNext,
	}
}

func performColumnsValidation(cols []string, entity *sqlbuilder.Struct) []string {
	entityCols := entity.Columns()

	if len(cols) == 0 {
		return entity.WithTag(defaultColTag).Columns()
	}

	validMap := make(map[string]struct{}, len(entityCols))
	for _, c := range entityCols {
		validMap[c] = struct{}{}
	}

	n := 0

	for _, c := range cols {
		if _, exists := validMap[c]; exists {
			cols[n] = c
			n++
		}
	}

	cols = cols[:n]

	if len(cols) == 0 {
		return entity.WithTag(defaultColTag).Columns()
	}

	return cols
}

func nilIfZeroUUID(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}

	return &id
}
