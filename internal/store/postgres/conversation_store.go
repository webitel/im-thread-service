package postgres

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	werrors "github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/store"
)

const conversationColumns = "id, domain_id, thread_id, created_at, closed_at, close_reason"

type conversationStore struct {
	db Querier
}

var _ store.ConversationStore = (*conversationStore)(nil)

func NewConversationStore(db Querier) *conversationStore {
	return &conversationStore{db: db}
}

func (s *conversationStore) Open(ctx context.Context, conv *model.Conversation) (*model.Conversation, error) {
	const query = `
		insert into im_thread.conversation (id, domain_id, thread_id)
		values (coalesce(@ID::uuid, uuidv7()), @DomainID, @ThreadID)
		returning ` + conversationColumns

	var id *uuid.UUID
	if conv.ID != uuid.Nil {
		id = &conv.ID
	}

	return s.queryOne(ctx, "postgres.conversation_store.open", query, pgx.NamedArgs{
		"ID":       id,
		"DomainID": conv.DomainID,
		"ThreadID": conv.ThreadID,
	})
}

func (s *conversationStore) FindOpen(ctx context.Context, threadID uuid.UUID, domainID int) (*model.Conversation, error) {
	const query = `
		select ` + conversationColumns + `
		from im_thread.conversation
		where thread_id = @ThreadID and domain_id = @DomainID and closed_at is null`

	return s.queryOne(ctx, "postgres.conversation_store.find_open", query, pgx.NamedArgs{
		"ThreadID": threadID,
		"DomainID": domainID,
	})
}

func (s *conversationStore) Get(ctx context.Context, id uuid.UUID, domainID int) (*model.Conversation, error) {
	const query = `
		select ` + conversationColumns + `
		from im_thread.conversation
		where id = @ID and domain_id = @DomainID`

	return s.queryOne(ctx, "postgres.conversation_store.get", query, pgx.NamedArgs{
		"ID":       id,
		"DomainID": domainID,
	})
}

func (s *conversationStore) Close(ctx context.Context, id uuid.UUID, domainID int, reason model.ConversationCloseReason) (*model.Conversation, error) {
	const query = `
		update im_thread.conversation
		set closed_at = now(), close_reason = @Reason
		where id = @ID and domain_id = @DomainID and closed_at is null
		returning ` + conversationColumns

	return s.queryOne(ctx, "postgres.conversation_store.close", query, pgx.NamedArgs{
		"ID":       id,
		"DomainID": domainID,
		"Reason":   string(reason),
	})
}

func (s *conversationStore) queryOne(ctx context.Context, op, query string, args pgx.NamedArgs) (*model.Conversation, error) {
	rows, err := s.db.Query(ctx, query, args)
	if err != nil {
		return nil, werrors.Internal("querying conversation", werrors.WithCause(err), werrors.WithID(op))
	}

	conv, err := pgx.CollectExactlyOneRow(rows, pgx.RowToAddrOfStructByName[model.Conversation])
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrConversationNotFound
		}

		return nil, werrors.Internal("querying conversation", werrors.WithCause(err), werrors.WithID(op))
	}

	return conv, nil
}
