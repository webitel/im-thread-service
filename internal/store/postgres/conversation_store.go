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

const conversationColumns = "id, domain_id, thread_id, created_at, closed_at, close_reason, flow_ended_at"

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

func (s *conversationStore) LockThread(ctx context.Context, threadID uuid.UUID, domainID int, senderID uuid.UUID) (*model.ConversationThread, error) {
	const op = "postgres.conversation_store.lock_thread"

	// The owner bot is read active or not: a thread keeps conversations after it left.
	const query = `
		select
			t.id as thread_id, t.domain_id,
			ob.thread_role as owner_bot_role,
			coalesce(d.is_bot, false) as sender_is_bot,
			d.thread_role as sender_role, d.invited_by as sender_invited_by
		from im_thread.thread t
		left join im_thread.thread_dialog ob on ob.id = t.owner_bot_id and ob.thread_id = t.id
		left join im_thread.thread_dialog d
			on d.thread_id = t.id and d.member_id = @SenderID and d.deleted_at is null
		where t.id = @ThreadID and t.domain_id = @DomainID
		for no key update of t`

	rows, err := s.db.Query(ctx, query, pgx.NamedArgs{
		"ThreadID": threadID,
		"DomainID": domainID,
		"SenderID": senderID,
	})
	if err != nil {
		return nil, werrors.Internal("locking thread", werrors.WithCause(err), werrors.WithID(op))
	}

	thread, err := pgx.CollectExactlyOneRow(rows, pgx.RowToAddrOfStructByNameLax[model.ConversationThread])
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, werrors.NotFound("thread not found", werrors.WithID(op))
		}

		return nil, werrors.Internal("locking thread", werrors.WithCause(err), werrors.WithID(op))
	}

	// A separate statement: it takes a snapshot after the lock is granted, so
	// it sees a conversation opened by the transaction that held the lock.
	conv, err := s.FindOpen(ctx, threadID, domainID)
	if err != nil && !errors.Is(err, store.ErrConversationNotFound) {
		return nil, err
	}

	if conv != nil {
		thread.ConversationID = &conv.ID
	}

	return thread, nil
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

func (s *conversationStore) List(ctx context.Context, threadID uuid.UUID, domainID, offset, limit int) ([]*model.Conversation, error) {
	const op = "postgres.conversation_store.list"

	const query = `
		select ` + conversationColumns + `
		from im_thread.conversation
		where thread_id = @ThreadID
			and (@DomainID::bigint = 0 or domain_id = @DomainID)
		order by created_at desc, id desc
		offset @Offset
		limit @Limit`

	rows, err := s.db.Query(ctx, query, pgx.NamedArgs{
		"ThreadID": threadID,
		"DomainID": domainID,
		"Offset":   offset,
		"Limit":    limit,
	})
	if err != nil {
		return nil, werrors.Internal("listing conversations", werrors.WithCause(err), werrors.WithID(op))
	}

	convs, err := pgx.CollectRows(rows, pgx.RowToAddrOfStructByName[model.Conversation])
	if err != nil {
		return nil, werrors.Internal("listing conversations", werrors.WithCause(err), werrors.WithID(op))
	}

	return convs, nil
}

func (s *conversationStore) MarkFlowEnded(ctx context.Context, id uuid.UUID, domainID int) error {
	const query = `
		update im_thread.conversation
		set flow_ended_at = coalesce(flow_ended_at, now())
		where id = @ID and domain_id = @DomainID and closed_at is null`

	return s.exec(ctx, "postgres.conversation_store.mark_flow_ended", query, pgx.NamedArgs{"ID": id, "DomainID": domainID})
}

func (s *conversationStore) ClearFlowEnded(ctx context.Context, threadID uuid.UUID, domainID int) error {
	const query = `
		update im_thread.conversation
		set flow_ended_at = null
		where thread_id = @ThreadID and domain_id = @DomainID and closed_at is null and flow_ended_at is not null`

	return s.exec(ctx, "postgres.conversation_store.clear_flow_ended", query, pgx.NamedArgs{"ThreadID": threadID, "DomainID": domainID})
}

func (s *conversationStore) exec(ctx context.Context, op, query string, args pgx.NamedArgs) error {
	if _, err := s.db.Exec(ctx, query, args); err != nil {
		return werrors.Internal("updating conversation", werrors.WithCause(err), werrors.WithID(op))
	}

	return nil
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

func (s *conversationStore) BeginConversation(
	ctx context.Context,
	threadID, memberID, startMessageID uuid.UUID,
	domainID int64,
) (uuid.UUID, error) {
	const stmt = `
		select im_thread.begin_conversation(
			@ThreadID::uuid,
			@DomainID::bigint,
			@MemberID::uuid,
			@StartMessageID::uuid);
	`

	rows, err := s.db.Query(ctx, stmt, pgx.NamedArgs{
		"ThreadID":       threadID,
		"DomainID":       domainID,
		"MemberID":       memberID,
		"StartMessageID": nilIfZeroUUID(startMessageID),
	})
	if err != nil {
		return uuid.Nil, werrors.Internal(
			"beginning conversation",
			werrors.WithCause(err),
			werrors.WithID("postgres.conversation_store.begin_conversation.query"),
		)
	}

	result, err := pgx.CollectOneRow(rows, pgx.RowTo[uuid.NullUUID])
	if err != nil {
		return uuid.Nil, werrors.Internal(
			"collecting beginned conversation id",
			werrors.WithCause(err),
			werrors.WithID("postgres.conversation_store.begin_conversation.collect"),
		)
	}

	if !result.Valid {
		return uuid.Nil, werrors.Wrap(store.ErrBeginConversationNil, werrors.WithID("postgres.conversation_store.begin_conversation.null_response"))
	}

	return result.UUID, nil
}
