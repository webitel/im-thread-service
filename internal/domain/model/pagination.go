package model

import "github.com/google/uuid"

type SortOrder string

const (
	SortAsc  SortOrder = "ASC"
	SortDesc SortOrder = "DESC"
)

type Pagination struct {
	Limit int
	Page  int
	Sort  string
}

type Page[T any] struct {
	Items      []T     `json:"items"`
	HasNext    bool    `json:"has_next"`
	Total      *int    `json:"total,omitempty"`
	NextCursor *Cursor `json:"next_cursor,omitempty"`
}

type Cursor struct {
	ID    uuid.UUID `json:"id"`
	Value *string   `json:"value,omitempty"`
}

type SortField struct {
	Field string
	Order SortOrder
}
