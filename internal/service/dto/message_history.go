package dto

import (
	"time"

	"github.com/google/uuid"
)

type (
	HistoryDocument struct {
		ID        uuid.UUID `json:"id" db:"id"`
		MessageID uuid.UUID `json:"message_id" db:"message_id"`
		FileID    int       `json:"file_id" db:"file_id"`
		Name      string    `json:"name" db:"name"`
		Mime      string    `json:"mime" db:"mime"`
		Size      int64     `json:"size" db:"size"`
		CreatedAt time.Time `json:"created_at" db:"created_at"`
		URL       string
	}

	HistoryImage struct {
		ID        uuid.UUID `json:"id" db:"id"`
		MessageID uuid.UUID `json:"message_id" db:"message_id"`
		FileID    int       `json:"file_id" db:"file_id"`
		Mime      string    `json:"mime" db:"mime"`
		Width     int       `json:"width" db:"width"`
		Height    int       `json:"height" db:"height"`
		CreatedAt time.Time `json:"created_at" db:"created_at"`
	}

	HistoryMessageMember struct {
		ID   uuid.UUID `json:"id" db:"id"`
		Role int       `json:"role" db:"role"`
	}

	HistoryMessage struct {
		ID        uuid.UUID      `json:"id" db:"id"`
		DomainID  int            `json:"domain_id" db:"domain_id"`
		ThreadID  uuid.UUID      `json:"thread_id" db:"thread_id"`
		SenderID  uuid.UUID      `json:"sender_id" db:"sender_id"`
		Type      int            `json:"type" db:"type"`
		Body      string         `json:"body" db:"body"`
		Metadata  map[string]any `json:"metadata" db:"metadata"`
		CreatedAt time.Time      `json:"created_at" db:"created_at"`
		UpdatedAt time.Time      `json:"updated_at" db:"updated_at"`

		Documents []*HistoryDocument    `json:"documents" db:"documents"`
		Images    []*HistoryImage       `json:"images" db:"images"`
		Member    *HistoryMessageMember `json:"member,omitempty" db:"member"`
	}

	HistoryMessageInputDTO struct {
		DomainID       int
		Fields         []string
		IDs            uuid.UUIDs
		ThreadIDs      uuid.UUIDs
		SenderIDs      uuid.UUIDs
		Types          []int
		Cursor         *HistoryMessageCursor
		Sort           string
		ConversationID uuid.UUID
		Size           int
		CallerID       uuid.UUID
		// SystemCall skips the thread membership check; DomainID is then required.
		SystemCall bool
		// SystemMessageAllowListTypes: nil = not restricted (no-op); non-nil
		// empty = block all system messages; non-nil non-empty = allow only
		// those Message.System.Type subtypes. Deliberately a single nilable
		// slice, not a slice + separate bool — see WithSystemMessageAllowList.
		SystemMessageAllowListTypes []string
	}

	SearchMessagesInputDTO struct {
		DomainID  int
		Fields    []string
		Term      string
		ThreadIDs uuid.UUIDs
		SenderIDs uuid.UUIDs
		Types     []int
		Cursor    *HistoryMessageCursor
		Size      int
		CallerID  uuid.UUID
		// See HistoryMessageInputDTO.SystemMessageAllowListTypes.
		SystemMessageAllowListTypes []string
	}

	HistoryMessageCursor struct {
		CreatedAt time.Time
		ID        uuid.UUID
		Direction bool
		Around    bool
	}

	GetMessageRevisionsRequest struct {
		MessageID uuid.UUID
		DomainID  int32
		CallerID  uuid.UUID
	}

	CheckFileAccessRequest struct {
		FileID     int64
		DomainID   int32
		CallerID   uuid.UUID
		SystemCall bool
	}

	LeftThreadsMessageHistoryInputDTO struct {
		DomainID   int
		Fields     []string
		ThreadID   uuid.UUID
		SenderIDs  uuid.UUIDs
		Types      []int
		PeriodFrom time.Time
		PeriodTo   time.Time
		Cursor     *HistoryMessageCursor
		Size       int
		// See HistoryMessageInputDTO.SystemMessageAllowListTypes.
		SystemMessageAllowListTypes []string
	}
)
