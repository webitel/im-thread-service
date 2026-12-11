package service

import (
	"context"
	"log/slog"

	"github.com/google/uuid"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/service/dto"
	"github.com/webitel/im-thread-service/internal/store"
)

const (
	defaultConversationPageSize = 20
	maxConversationPageSize     = 100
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
	var conversationID uuid.UUID

	err := c.uow.WithinTransaction(ctx, func(ctx context.Context, uow store.UnitOfWork) error {
		conversation, err := uow.Conversations().BeginConversation(
			ctx,
			threadID,
			memberID,
			startMessageID,
			domainID,
		)
		if err != nil {
			if errors.Is(err, store.ErrConversationBeginNil) {
				c.log.WarnContext(
					ctx,
					"empty conversation for thread",
					slog.String("thread_id", threadID.String()),
					slog.String("member_id", memberID.String()),
					slog.Any("error", err),
				)

				return nil
			}

			return err
		}

		conversationID = conversation.ID

		e := conversation.OpenedEventV1()
		if err := uow.Outbox().Publish(ctx, e.Topic(), e); err != nil {
			return err
		}

		return nil
	})

	return conversationID, err
}

func (c *Conversation) List(ctx context.Context, in *dto.ListConversationsInput) ([]*model.Conversation, bool, error) {
	const op = "service.conversation.list"

	if in == nil || in.ThreadID == uuid.Nil {
		return nil, false, errors.InvalidArgument("thread_id is required", errors.WithID(op))
	}

	if in.SystemCall && in.DomainID <= 0 {
		return nil, false, errors.InvalidArgument("domain is required", errors.WithID(op))
	}

	if !in.SystemCall {
		if in.CallerID == uuid.Nil {
			return nil, false, errors.InvalidArgument("caller identity is required", errors.WithID(op))
		}

		ok, err := c.uow.ThreadPreviews().CanRead(ctx, in.ThreadID, in.CallerID, in.DomainID)
		if err != nil {
			return nil, false, err
		}

		if !ok {
			return nil, false, errThreadNotReadable(op + ".not_allowed")
		}
	}

	size := in.Size
	if size <= 0 {
		size = defaultConversationPageSize
	}

	size = min(size, maxConversationPageSize)
	page := max(in.Page, 1)

	convs, err := c.uow.Conversations().List(ctx, in.ThreadID, in.DomainID, (page-1)*size, size+1)
	if err != nil {
		return nil, false, err
	}

	next := len(convs) > size
	if next {
		convs = convs[:size]
	}

	return convs, next, nil
}

func (c *Conversation) ReportFlowLost(ctx context.Context, threadID, memberID, conversationID string) error {
	return c.uow.WithinTransaction(ctx, func(ctx context.Context, uow store.UnitOfWork) error {
		conversation, err := uow.Conversations().ReportFlowLost(ctx, threadID, memberID, conversationID)
		if err != nil {
			if errors.Is(err, store.ErrConversationFlowLostNoRows) {
				c.log.InfoContext(
					ctx,
					"zero conversations closed during flow lost",
					slog.Any("error", err),
					slog.String("conversation_id", conversationID),
					slog.String("member_id", memberID),
					slog.String("thread_id", threadID),
				)

				return nil
			}

			return err
		}

		closedEvent := conversation.ClosedEventV1()

		if err := uow.Outbox().Publish(ctx, closedEvent.Topic(), closedEvent); err != nil {
			return err
		}

		return nil
	})
}

func (c *Conversation) BatchReportFlowLost(ctx context.Context, batch []*model.ConversationFlowLost) error {
	if len(batch) == 0 {
		c.log.InfoContext(ctx, "received zero length report flow lost batch request, returning")

		return nil
	}

	return c.uow.WithinTransaction(ctx, func(ctx context.Context, uow store.UnitOfWork) error {
		closed, err := uow.Conversations().BatchReportFlowLost(ctx, batch)
		if err != nil {
			return err
		}

		for _, cl := range closed {
			e := cl.ClosedEventV1()

			if err := uow.Outbox().Publish(ctx, e.Topic(), e); err != nil {
				c.log.ErrorContext(
					ctx,
					"saving closed conversation for outbox publications",
					slog.Any("error", err),
					slog.String("conversation_id", cl.ID.String()),
				)
			}
		}

		return nil
	})
}
