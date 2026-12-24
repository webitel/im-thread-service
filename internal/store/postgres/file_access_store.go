package postgres

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/store"
	queryobject "github.com/webitel/im-thread-service/internal/store/query_object"
)

type fileAccessStore struct {
	db Querier
}

func NewFileAccessStore(db Querier) store.FileAccessStore {
	return &fileAccessStore{db: db}
}

var fileAccessQuery = queryobject.CompactSQL(`
	with recursive readable(id) as (
		select td.thread_id
		from im_thread.thread_dialog td
		where td.member_id = @CallerID and td.deleted_at is null
		union
		select pv.thread_id
		from im_thread.thread_preview pv
		where pv.contact_id = @CallerID and pv.revoked_at is null and pv.expires_at > now()
		union
		select tm.absorbed_thread_id
		from im_thread.thread_merge tm
		join readable on tm.survivor_thread_id = readable.id
	),
	attached(message_id) as (
		select d.message_id from im_message.message_documents d where d.file_id = @FileID
		union
		select i.message_id from im_message.message_images i where i.file_id = @FileID
	)
	select m.id as message_id, m.thread_id
	from attached a
	join im_message.messages m on m.id = a.message_id
	where m.domain_id = @DomainID
	  and m.deleted_at is null
	  and (
		@SystemCall::bool
		or m.thread_id = any(array(select id from readable))
		or exists (
			select 1
			from im_thread.thread_dialog left_td
			where left_td.thread_id = m.thread_id
			  and left_td.member_id = @CallerID
			  and left_td.deleted_at is not null
			  and m.created_at between left_td.created_at and left_td.deleted_at
		)
	  )
	order by m.created_at desc
	limit 1
`)

func (s *fileAccessStore) Find(ctx context.Context, fileID int64, domainID int32, callerID uuid.UUID, systemCall bool) (*model.FileAccess, error) {
	rows, err := s.db.Query(ctx, fileAccessQuery, pgx.NamedArgs{
		"FileID":     fileID,
		"DomainID":   domainID,
		"CallerID":   callerID,
		"SystemCall": systemCall,
	})
	if err != nil {
		return nil, errors.Internal(
			"executing file access query",
			errors.WithCause(err),
			errors.WithID("postgres.file_access.find.query"),
		)
	}

	access, err := pgx.CollectExactlyOneRow(rows, pgx.RowToAddrOfStructByName[model.FileAccess])
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrFileNotVisible
		}

		return nil, errors.Internal(
			"collecting file access",
			errors.WithCause(err),
			errors.WithID("postgres.file_access.find.collecting"),
		)
	}

	return access, nil
}
