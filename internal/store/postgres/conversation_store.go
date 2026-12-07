package postgres

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/grpc/codes"

	werrors "github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/store"
)

const conversationColumns = "id, domain_id, thread_id, created_at, closed_at, close_reason, first_message_id, flow_ended_at"

type conversationStore struct {
	db Querier
}

var _ store.ConversationStore = (*conversationStore)(nil)

func NewConversationStore(db Querier) *conversationStore {
	return &conversationStore{db: db}
}

func (s *conversationStore) Open(ctx context.Context, conv *model.Conversation) (*model.Conversation, error) {
	const op = "postgres.conversation_store.open"

	if conv == nil || conv.ThreadID == uuid.Nil || conv.FirstMessageID == uuid.Nil || conv.DomainID <= 0 {
		return nil, werrors.InvalidArgument("thread_id, domain_id and first_message_id are required", werrors.WithID(op))
	}

	// The thread row is locked first, the same order as
	// ThreadStore.LockForUpdate, so an Open never deadlocks with a writer that
	// holds the thread. FOR NO KEY UPDATE, the lock a message insert already
	// takes on the thread (last_seq), so it does not wait on the foreign key
	// checks (FOR KEY SHARE) of transactions that insert rows of the thread. It is selected with its domain and the first message
	// with its thread, so nothing of another domain or thread is ever linked.
	// A taken id or an already open conversation inserts nothing instead of
	// failing, which keeps the caller's transaction usable. created_at is the
	// statement's clock, not the transaction start, so conversations opened in
	// one transaction still order by time whatever their ids.
	const query = `
		with t as (
			select id, domain_id
			from im_thread.thread
			where id = @ThreadID and domain_id = @DomainID
			for no key update
		),
		ins as (
			insert into im_thread.conversation (id, domain_id, thread_id, created_at, first_message_id)
			select coalesce(@ID::uuid, uuidv7()), t.domain_id, t.id, clock_timestamp(), m.id
			from t
			join im_message.messages m on m.id = @FirstMessageID and m.thread_id = t.id and m.domain_id = t.domain_id
			where not exists (select 1 from im_thread.conversation c where c.id = @ID::uuid)
			on conflict (thread_id) where closed_at is null do nothing
			returning ` + conversationColumns + `
		),
		upd as (
			update im_thread.thread t
			set conversation_id = ins.id
			from ins
			where t.id = ins.thread_id
		)
		select ` + conversationColumns + ` from ins`

	var id *uuid.UUID
	if conv.ID != uuid.Nil {
		id = &conv.ID
	}

	args := pgx.NamedArgs{
		"ID":             id,
		"ThreadID":       conv.ThreadID,
		"DomainID":       conv.DomainID,
		"FirstMessageID": conv.FirstMessageID,
	}

	rows, err := s.db.Query(ctx, query, args)
	if err != nil {
		return nil, openError(err, op)
	}

	opened, err := pgx.CollectExactlyOneRow(rows, pgx.RowToAddrOfStructByNameLax[model.Conversation])
	if err == nil {
		return opened, nil
	}

	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, openError(err, op)
	}

	return nil, s.whyNotOpened(ctx, op, args)
}

// whyNotOpened tells apart the reasons Open inserted no row.
func (s *conversationStore) whyNotOpened(ctx context.Context, op string, args pgx.NamedArgs) error {
	const query = `
		select
			exists (
				select 1 from im_thread.thread
				where id = @ThreadID and domain_id = @DomainID
			),
			exists (
				select 1 from im_message.messages
				where id = @FirstMessageID and thread_id = @ThreadID and domain_id = @DomainID
			),
			exists (
				select 1 from im_thread.conversation
				where id = @ID::uuid
			)`

	var threadFound, messageFound, idTaken bool
	if err := s.db.QueryRow(ctx, query, args).Scan(&threadFound, &messageFound, &idTaken); err != nil {
		return werrors.Internal("opening conversation", werrors.WithCause(err), werrors.WithID(op))
	}

	switch {
	case !threadFound:
		return werrors.NotFound("thread not found", werrors.WithID(op))
	case !messageFound:
		return werrors.NotFound("first message not found in the thread", werrors.WithID(op))
	case idTaken:
		return errConversationIDTaken(nil, op)
	default:
		return store.ErrConversationAlreadyOpen
	}
}

// openError maps a failed insert. A unique violation is left only to a
// concurrent insert of the same caller-chosen id; it aborts the transaction
// like any statement error.
func openError(err error, op string) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return errConversationIDTaken(pgErr, op)
	}

	return werrors.Internal("opening conversation", werrors.WithCause(err), werrors.WithID(op))
}

func errConversationIDTaken(cause error, op string) error {
	return werrors.New("conversation id already exists",
		werrors.WithCause(cause), werrors.WithCode(codes.AlreadyExists), werrors.WithID(op))
}

func (s *conversationStore) FindOpen(ctx context.Context, threadID uuid.UUID, domainID int) (*model.Conversation, error) {
	const query = `
		select ` + conversationColumns + `
		from im_thread.conversation
		where thread_id = @ThreadID and domain_id = @DomainID and closed_at is null`

	return s.findOne(ctx, "postgres.conversation_store.find_open", query, pgx.NamedArgs{
		"ThreadID": threadID,
		"DomainID": domainID,
	})
}

func (s *conversationStore) FindLatest(ctx context.Context, threadID uuid.UUID, domainID int) (*model.Conversation, error) {
	// created_at is the clock at insert (see Open); id only breaks an exact tie.
	const query = `
		select ` + conversationColumns + `
		from im_thread.conversation
		where thread_id = @ThreadID and domain_id = @DomainID
		order by created_at desc, id desc
		limit 1`

	return s.findOne(ctx, "postgres.conversation_store.find_latest", query, pgx.NamedArgs{
		"ThreadID": threadID,
		"DomainID": domainID,
	})
}

func (s *conversationStore) Get(ctx context.Context, id uuid.UUID, domainID int) (*model.Conversation, error) {
	const query = `
		select ` + conversationColumns + `
		from im_thread.conversation
		where id = @ID and domain_id = @DomainID`

	return s.findOne(ctx, "postgres.conversation_store.get", query, pgx.NamedArgs{
		"ID":       id,
		"DomainID": domainID,
	})
}

func (s *conversationStore) Close(ctx context.Context, id uuid.UUID, domainID int, reason model.ConversationCloseReason) (bool, error) {
	const op = "postgres.conversation_store.close"

	if !reason.Valid() {
		return false, werrors.InvalidArgument("unknown conversation close reason", werrors.WithID(op), werrors.WithValue("reason", string(reason)))
	}

	args := pgx.NamedArgs{
		"ID":       id,
		"DomainID": domainID,
		"Reason":   string(reason),
	}

	// The thread row is locked first (FOR NO KEY UPDATE, see Open), the same
	// order as ThreadStore.LockForUpdate and Open, so a Close never deadlocks
	// with a writer that holds the thread.
	const lock = `
		select t.id
		from im_thread.thread t
		join im_thread.conversation c on c.thread_id = t.id
		where c.id = @ID and c.domain_id = @DomainID
		for no key update of t`

	var threadID uuid.UUID
	if err := s.db.QueryRow(ctx, lock, args).Scan(&threadID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}

		return false, werrors.Internal("locking conversation thread", werrors.WithCause(err), werrors.WithID(op))
	}

	// thread.conversation_id is cleared only while it still points at this
	// conversation, so closing an old one never detaches a newer open one.
	const query = `
		with closed as (
			update im_thread.conversation
			set closed_at = clock_timestamp(), close_reason = @Reason
			where id = @ID and domain_id = @DomainID and closed_at is null
			returning id, thread_id
		),
		detached as (
			update im_thread.thread t
			set conversation_id = null
			from closed
			where t.id = closed.thread_id and t.conversation_id = closed.id
		)
		select count(*) from closed`

	var closed int
	if err := s.db.QueryRow(ctx, query, args).Scan(&closed); err != nil {
		return false, werrors.Internal("closing conversation", werrors.WithCause(err), werrors.WithID(op))
	}

	return closed > 0, nil
}

func (s *conversationStore) findOne(ctx context.Context, op, query string, args pgx.NamedArgs) (*model.Conversation, error) {
	rows, err := s.db.Query(ctx, query, args)
	if err != nil {
		return nil, werrors.Internal("reading conversation", werrors.WithCause(err), werrors.WithID(op))
	}

	conv, err := pgx.CollectExactlyOneRow(rows, pgx.RowToAddrOfStructByNameLax[model.Conversation])
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrConversationNotFound
		}

		return nil, werrors.Internal("reading conversation", werrors.WithCause(err), werrors.WithID(op))
	}

	return conv, nil
}
