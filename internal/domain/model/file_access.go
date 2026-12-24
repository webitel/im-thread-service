package model

import "github.com/google/uuid"

type FileAccess struct {
	MessageID uuid.UUID `db:"message_id"`
	ThreadID  uuid.UUID `db:"thread_id"`
}
