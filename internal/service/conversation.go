package service

import (
	"context"
	"log/slog"

	"github.com/google/uuid"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/store"
)

type Conversation struct {
	uow store.UnitOfWork
	log *slog.Logger
}

func NewConversation(uow store.UnitOfWork, log *slog.Logger) *Conversation {
	return &Conversation{uow: uow, log: log}
}

func (c *Conversation) Begin(
	ctx context.Context,
	threadID, memberID, startMessageID uuid.UUID,
	domainID int64,
) (uuid.UUID, error) {
	conversationID, err := c.uow.Conversations().BeginConversation(
		ctx,
		threadID,
		memberID,
		startMessageID,
		domainID,
	)
	if err != nil {
		if errors.Is(err, store.ErrBeginConversationNil) {
			c.log.WarnContext(
				ctx,
				"empty conversation for thread",
				slog.String("thread_id", threadID.String()),
				slog.String("member_id", memberID.String()),
				slog.Any("error", err),
			)

			return uuid.Nil, nil
		}

		return uuid.Nil, err
	}

	return conversationID, nil
}
