package dto

import "github.com/google/uuid"

type ListConversationsInput struct {
	ThreadID   uuid.UUID
	DomainID   int
	CallerID   uuid.UUID
	SystemCall bool
	Page       int
	Size       int
}
