package postgres

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/store"
	queryobject "github.com/webitel/im-thread-service/internal/store/query_object"
)

type messageStore struct {
	db Querier
}

func NewMessageStore(q Querier) store.MessageStore {
	return &messageStore{db: q}
}

func validateMessageForSave(msg *model.Message, operationID string) error {
	if msg == nil {
		return errors.InvalidArgument("message cannot be nil", errors.WithID(operationID))
	}

	if msg.ThreadID == uuid.Nil {
		return errors.InvalidArgument("message thread id cannot be nil", errors.WithID(operationID))
	}

	if msg.DomainID <= 0 {
		return errors.InvalidArgument("message domain id must be greater than zero", errors.WithID(operationID))
	}

	if msg.Type == model.MessageTypeSystem {
		return nil
	}

	if msg.Member == nil {
		return errors.InvalidArgument("message member cannot be nil", errors.WithID(operationID))
	}

	if msg.Member.ID == uuid.Nil {
		return errors.InvalidArgument("message member id cannot be nil", errors.WithID(operationID))
	}

	return nil
}

func replyToArg(msg *model.Message) *uuid.UUID {
	if msg.ReplyTo == nil {
		return nil
	}

	id := msg.ReplyTo.MessageID

	return &id
}

const forwardOriginColumns = `forward_origin_kind, forward_origin_sender_id, forward_origin_sender_name,
	forward_origin_sender_iss, forward_origin_sender_sub, forward_origin_sent_at, forward_from_message_id`

func nullIfEmpty(s string) *string {
	if s == "" {
		return nil
	}

	return &s
}

func addForwardOriginArgs(args pgx.NamedArgs, msg *model.Message) pgx.NamedArgs {
	origin := msg.ForwardOrigin
	if origin == nil {
		args["ForwardOriginKind"] = nil
		args["ForwardOriginSenderID"] = nil
		args["ForwardOriginSenderName"] = nil
		args["ForwardOriginSenderIss"] = nil
		args["ForwardOriginSenderSub"] = nil
		args["ForwardOriginSentAt"] = nil
		args["ForwardFromMessageID"] = nil

		return args
	}

	args["ForwardOriginKind"] = int16(origin.Kind)
	args["ForwardOriginSenderID"] = origin.SenderID
	args["ForwardOriginSenderName"] = origin.SenderName
	args["ForwardOriginSenderIss"] = nullIfEmpty(origin.SenderIss)
	args["ForwardOriginSenderSub"] = nullIfEmpty(origin.SenderSub)
	args["ForwardFromMessageID"] = origin.SourceMessageID

	if origin.OriginalSentAt > 0 {
		args["ForwardOriginSentAt"] = time.UnixMilli(origin.OriginalSentAt).UTC()
	} else {
		args["ForwardOriginSentAt"] = nil
	}

	return args
}

func (m *messageStore) SaveMessage(ctx context.Context, msg *model.Message) (*model.Message, error) {
	if err := validateMessageForSave(msg, "postgres.message.save_message"); err != nil {
		return nil, err
	}

	const query = `
		with s as (
			update im_thread.thread set last_seq = last_seq + 1 where id = @ThreadID returning last_seq
		)
		insert into im_message.messages (
			domain_id, thread_id, sender_id, member_id, type, body, metadata, origin_sender, reply_to, seq, conversation_id,
			` + forwardOriginColumns + `
		)
		select
			@DomainID, @ThreadID, @SenderID, @MemberID, @Type, @Body, @Metadata, @OriginSender, @ReplyTo, s.last_seq, @ConversationID,
			@ForwardOriginKind, @ForwardOriginSenderID, @ForwardOriginSenderName, @ForwardOriginSenderIss, @ForwardOriginSenderSub, @ForwardOriginSentAt, @ForwardFromMessageID
		from s
		returning
			id, domain_id, thread_id, member_id, type, body, metadata, created_at, updated_at, seq, conversation_id,
			jsonb_build_object('id', sender_id) as "from"
	`

	args := addForwardOriginArgs(pgx.NamedArgs{
		"DomainID":       msg.DomainID,
		"ThreadID":       msg.ThreadID,
		"SenderID":       msg.GetSender(),
		"MemberID":       msg.Member.ID,
		"Type":           msg.Type,
		"Body":           msg.Body,
		"Metadata":       msg.Metadata,
		"OriginSender":   msg.GetOriginSender(),
		"ReplyTo":        replyToArg(msg),
		"ConversationID": msg.ConversationID,
	}, msg)

	rows, err := m.db.Query(ctx, query, args)
	if err != nil {
		return nil, errors.Internal("executing save message query", errors.WithCause(err), errors.WithID("postgres.message.save.query"))
	}

	savedMessage, err := pgx.CollectExactlyOneRow(rows, pgx.RowToAddrOfStructByNameLax[model.Message])
	if err != nil {
		return nil, errors.Internal("collecting saved message", errors.WithCause(err), errors.WithID("postgres.message.save.collecting"))
	}

	// BotControllerMemberID is a passthrough field (db:"-") — it is never stored nor
	// returned by the query, so the freshly scanned savedMessage would drop it. Carry it
	// over from the input so the created event (built from the saved message) still carries
	// the active bot controller for downstream routing.
	savedMessage.BotControllerMemberID = msg.BotControllerMemberID

	return savedMessage, nil
}

func (m *messageStore) GetReplyPreview(ctx context.Context, id uuid.UUID, domainID int32) (*model.ReplyToPreview, error) {
	const query = `
		select
			m.id as message_id,
			m.thread_id,
			m.sender_id,
			m.type,
			left(coalesce(m.body, ''), 256) as body,
			(extract(epoch from m.created_at) * 1000)::bigint as created_at,
			coalesce(
				(select jsonb_build_object('kind', 'document', 'name', d.name, 'mime', d.mime)
					from im_message.message_documents d
					where d.message_id = m.id
					order by d.created_at
					limit 1),
				(select jsonb_build_object('kind', 'image', 'mime', i.mime)
					from im_message.message_images i
					where i.message_id = m.id
					order by i.created_at
					limit 1),
				(select jsonb_build_object('kind', 'contact', 'name',
						coalesce(nullif(c.name, ''), nullif(c.phone_number, ''), nullif(c.email, '')))
					from im_message.message_contacts c
					where c.message_id = m.id
					limit 1),
				(select jsonb_build_object('kind', 'location',
						'name', nullif(l.name, ''),
						'address', nullif(l.address, ''))
					from im_message.message_locations l
					where l.message_id = m.id
					limit 1)
			) as attachment
		from im_message.messages m
		where m.id = @ID and m.domain_id = @DomainID and m.deleted_at is null
	`

	args := pgx.NamedArgs{
		"ID":       id,
		"DomainID": domainID,
	}

	rows, err := m.db.Query(ctx, query, args)
	if err != nil {
		return nil, errors.Internal("executing reply preview query", errors.WithCause(err), errors.WithID("postgres.message.reply_preview.query"))
	}

	preview, err := pgx.CollectExactlyOneRow(rows, pgx.RowToAddrOfStructByNameLax[model.ReplyToPreview])
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrReplyTargetNotFound
		}

		return nil, errors.Internal("collecting reply preview", errors.WithCause(err), errors.WithID("postgres.message.reply_preview.collecting"))
	}

	return preview, nil
}

func (m *messageStore) EditMessage(ctx context.Context, msg *model.Message) (*model.Message, error) {
	if msg == nil {
		return nil, errors.InvalidArgument("message cannot be nil", errors.WithID("postgres.message.edit_message"))
	}

	if msg.ID == uuid.Nil {
		return nil, errors.InvalidArgument("message id cannot be nil", errors.WithID("postgres.message.edit_message"))
	}

	if msg.From.ID == uuid.Nil {
		return nil, errors.InvalidArgument("editor id cannot be nil", errors.WithID("postgres.message.edit_message"))
	}

	const query = `
		with target as (
			select
				m.id, m.domain_id, m.body,
				coalesce((
					select max(r.version)
					from im_message.message_revisions r
					where r.message_id = m.id
				), 0) as last_version,
				(
					select count(*)::int
					from im_message.message_revisions r
					where r.message_id = m.id
				) as rev_count
			from im_message.messages m
			where m.id = @ID
			  and m.deleted_at is null
			  and (m.sender_id = @EditorID or m.origin_sender = @EditorID)
			  and exists (
				select 1
				from im_thread.thread_dialog td
				where td.thread_id = m.thread_id
				  and td.member_id = @EditorID
				  and td.deleted_at is null
			  )
		),
		updated as (
			update im_message.messages m
			set body = @Body,
			    edited = true,
			    updated_at = now()
			from target t
			where m.id = t.id
			returning
				m.id, m.domain_id, m.thread_id, m.member_id, m.type, m.body, m.metadata,
				m.created_at, m.updated_at, m.edited, m.seq, m.conversation_id
		),
		revision as (
			insert into im_message.message_revisions
				(message_id, domain_id, version, body, changed_by, changed_at)
			select
				u.id, u.domain_id, t.last_version + 1,
				coalesce(t.body, ''), @EditorID, u.updated_at
			from updated u
			join target t on t.id = u.id
		)
		-- seq is nullable in the schema; a missing one must not fail the edit.
		select
			u.id, u.domain_id, u.thread_id, u.member_id, u.type, u.body, u.metadata,
			u.created_at, u.updated_at, u.edited, coalesce(u.seq, 0) as seq, u.conversation_id,
			t.rev_count + 2 as version
		from updated u
		join target t on t.id = u.id
	`

	args := pgx.NamedArgs{
		"ID":       msg.ID,
		"EditorID": msg.From.ID,
		"Body":     msg.Body,
	}

	rows, err := m.db.Query(ctx, query, args)
	if err != nil {
		return nil, errors.Internal("executing edit message query", errors.WithCause(err), errors.WithID("postgres.message.edit.query"))
	}

	edited, err := pgx.CollectExactlyOneRow(rows, pgx.RowToAddrOfStructByNameLax[model.Message])
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, errors.Forbidden(
				"message cannot be edited: not found, not authored by the editor, or the chat is closed",
				errors.WithCause(err),
				errors.WithID("postgres.message.edit.not_allowed"),
			)
		}

		if conflict := uniqueViolation(err, "message was edited concurrently, retry"); conflict != nil {
			return nil, conflict
		}

		return nil, errors.Internal("collecting edited message", errors.WithCause(err), errors.WithID("postgres.message.edit.collecting"))
	}

	return edited, nil
}

func (m *messageStore) DeleteMessages(ctx context.Context, ids []uuid.UUID, deleterID uuid.UUID) (*model.MessageDeleteResult, error) {
	if len(ids) == 0 {
		return nil, errors.InvalidArgument("message ids cannot be empty", errors.WithID("postgres.message.delete_messages"))
	}

	if deleterID == uuid.Nil {
		return nil, errors.InvalidArgument("deleter id cannot be nil", errors.WithID("postgres.message.delete_messages"))
	}

	const query = `
		with target as (
			select
				m.id, m.domain_id, m.thread_id, m.member_id, m.sender_id, m.type,
				m.created_at, m.updated_at, m.deleted_at, m.conversation_id,
				(m.deleted_at is null) as was_live,
				coalesce(m.sender_id = @DeleterID or m.origin_sender = @DeleterID, false) as is_author,
				(d.id is not null) as is_member,
				(d.deleted_at is not null) as chat_closed,
				-- can_delete_messages is granted by default and revoked per
				-- member; a dialog with no permission row at all (rows
				-- predating the table) keeps the default.
				coalesce(d.can_delete_messages, true) as can_delete
			from im_message.messages m
			left join lateral (
				select td.id, td.deleted_at, tp.can_delete_messages
				from im_thread.thread_dialog td
				left join im_thread.thread_permission tp on tp.thread_dialog_id = td.id
				where td.thread_id = m.thread_id
				  and td.member_id = @DeleterID
				order by td.deleted_at nulls first
				limit 1
			) d on true
			where m.id = any(@IDs)
		),
		updated as (
			update im_message.messages m
			set deleted_at = now(),
			    deleted_by = @DeleterID,
			    updated_at = now()
			from target t
			where m.id = t.id
			  and t.was_live and t.is_author and t.is_member
			  and not t.chat_closed and t.can_delete
			returning
				m.id, m.domain_id, m.thread_id, m.member_id, m.sender_id, m.type,
				m.created_at, m.updated_at, m.deleted_at, m.conversation_id
		)
		select
			u.id, u.domain_id, u.thread_id, u.member_id, u.sender_id, u.type,
			u.created_at, u.updated_at, u.deleted_at, u.conversation_id,
			@Deleted::smallint as reason
		from updated u
		union all
		select
			t.id, t.domain_id, t.thread_id, t.member_id, t.sender_id, t.type,
			t.created_at, t.updated_at, t.deleted_at, t.conversation_id,
			case
				when not t.is_member then @NotFound::smallint
				when not t.is_author then @NotAuthor::smallint
				when not t.was_live then @AlreadyDeleted::smallint
				when t.chat_closed then @ChatClosed::smallint
				else @NotAllowed::smallint
			end as reason
		from target t
		where not (
			t.was_live and t.is_author and t.is_member
			and not t.chat_closed and t.can_delete
		)
	`

	args := pgx.NamedArgs{
		"IDs":            ids,
		"DeleterID":      deleterID,
		"Deleted":        int16(model.MessageSkipUnspecified),
		"NotFound":       int16(model.MessageSkipNotFound),
		"NotAuthor":      int16(model.MessageSkipNotAuthor),
		"AlreadyDeleted": int16(model.MessageSkipAlreadyDeleted),
		"ChatClosed":     int16(model.MessageSkipChatClosed),
		"NotAllowed":     int16(model.MessageSkipNotAllowed),
	}

	rows, err := m.db.Query(ctx, query, args)
	if err != nil {
		return nil, errors.Internal("executing delete messages query", errors.WithCause(err), errors.WithID("postgres.message.delete.query"))
	}

	classified, err := pgx.CollectRows(rows, pgx.RowToAddrOfStructByNameLax[model.Message])
	if err != nil {
		if conflict := uniqueViolation(err, "message was changed concurrently, retry"); conflict != nil {
			return nil, conflict
		}

		return nil, errors.Internal("collecting deleted messages", errors.WithCause(err), errors.WithID("postgres.message.delete.collecting"))
	}

	return splitDeleteOutcome(ids, classified), nil
}

// errNotRetryable is the single answer for every retry_of that cannot be
// replaced, so a caller cannot probe other authors' messages through it.
func errNotRetryable() error {
	return errors.InvalidArgument(
		"retry_of must be a live message of yours in this chat that failed to send",
		errors.WithID("postgres.message.replace_failed.not_retryable"),
	)
}

func (m *messageStore) ReplaceFailedMessage(ctx context.Context, originalID, replacementID, threadID, actorID uuid.UUID) (*model.Message, error) {
	// The author is matched on coalesce(origin_sender, sender_id): with send_as,
	// sender_id is the shared identity every agent sends as, origin_sender the
	// agent who actually sent the message.
	const query = `
		with target as (
			select m.id
			from im_message.messages m
			where m.id = @OriginalID
			  and m.thread_id = @ThreadID
			  and m.deleted_at is null
			  and m.type = any(@RetryableTypes::smallint[])
			  and coalesce(m.origin_sender, m.sender_id) = @ActorID
			  and exists (select 1 from im_message.message_errors e where e.message_id = m.id)
			for update of m
		),
		updated as (
			update im_message.messages m
			set deleted_at = now(),
			    deleted_by = @ActorID,
			    updated_at = now()
			from target t
			where m.id = t.id
			returning
				m.id, m.domain_id, m.thread_id, m.member_id, m.sender_id, m.type,
				m.created_at, m.updated_at, m.deleted_at, m.conversation_id
		),
		retried as (
			insert into im_message.message_retries (message_id, retried_by, domain_id)
			select u.id, @ReplacementID, u.domain_id
			from updated u
		)
		select
			u.id, u.domain_id, u.thread_id, u.member_id, u.sender_id, u.type,
			u.created_at, u.updated_at, u.deleted_at, u.conversation_id
		from updated u
	`

	args := pgx.NamedArgs{
		"OriginalID":     originalID,
		"ReplacementID":  replacementID,
		"ThreadID":       threadID,
		"ActorID":        actorID,
		"RetryableTypes": retryableTypes(),
	}

	rows, err := m.db.Query(ctx, query, args)
	if err != nil {
		return nil, errors.Internal("executing replace failed message query", errors.WithCause(err), errors.WithID("postgres.message.replace_failed.query"))
	}

	replaced, err := pgx.CollectRows(rows, pgx.RowToAddrOfStructByNameLax[model.Message])
	if err != nil {
		return nil, errors.Internal("collecting replaced message", errors.WithCause(err), errors.WithID("postgres.message.replace_failed.collecting"))
	}

	if len(replaced) == 0 {
		return nil, errNotRetryable()
	}

	return replaced[0], nil
}

func (m *messageStore) GetRetryTarget(ctx context.Context, id uuid.UUID, domainID int32) (*model.RetryTarget, error) {
	const query = `
		select
			m.id,
			m.thread_id,
			m.conversation_id,
			coalesce(m.origin_sender, m.sender_id) as author_id,
			(m.deleted_at is not null) as deleted,
			(m.type = any(@RetryableTypes::smallint[])
				and exists (select 1 from im_message.message_errors e where e.message_id = m.id)) as failed,
			rt.retried_by,
			coalesce(r.origin_sender, r.sender_id) as retried_by_author,
			r.thread_id as retried_by_thread
		from im_message.messages m
		left join im_message.message_retries rt on rt.message_id = m.id
		left join im_message.messages r on r.id = rt.retried_by
		where m.id = @ID
		  and m.domain_id = @DomainID
	`

	args := pgx.NamedArgs{
		"ID":             id,
		"DomainID":       domainID,
		"RetryableTypes": retryableTypes(),
	}

	rows, err := m.db.Query(ctx, query, args)
	if err != nil {
		return nil, errors.Internal("executing retry target query", errors.WithCause(err), errors.WithID("postgres.message.retry_target.query"))
	}

	target, err := pgx.CollectExactlyOneRow(rows, pgx.RowToAddrOfStructByNameLax[model.RetryTarget])
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil //nolint:nilnil // no such message: the caller treats it as not retryable
		}

		return nil, errors.Internal("collecting retry target", errors.WithCause(err), errors.WithID("postgres.message.retry_target.collecting"))
	}

	return target, nil
}

func retryableTypes() []int16 {
	types := make([]int16, 0, 4)

	for t := model.MessageTypeUnknown; t <= model.MessageTypeContact; t++ {
		if t.Retryable() {
			types = append(types, int16(t))
		}
	}

	return types
}

// splitDeleteOutcome sorts the classified rows into the two halves of the
// result: the query reports no reason for the rows it just deleted. Ids it
// returned no row for never existed, so they complete the skipped half as
// not_found.
func splitDeleteOutcome(ids []uuid.UUID, classified []*model.Message) *model.MessageDeleteResult {
	deleted, skipped := splitSkipOutcome(ids, classified)

	return &model.MessageDeleteResult{Deleted: deleted, Skipped: skipped}
}

func splitSkipOutcome(ids []uuid.UUID, classified []*model.Message) ([]*model.Message, []model.MessageSkip) {
	kept := make([]*model.Message, 0, len(classified))
	skipped := make([]model.MessageSkip, 0, len(ids))
	seen := make(map[uuid.UUID]struct{}, len(ids))

	for _, msg := range classified {
		if _, ok := seen[msg.ID]; ok {
			continue
		}

		seen[msg.ID] = struct{}{}

		if msg.SkipReason == model.MessageSkipUnspecified {
			kept = append(kept, msg)

			continue
		}

		skipped = append(skipped, model.MessageSkip{ID: msg.ID, Reason: msg.SkipReason})
	}

	for _, id := range ids {
		if _, ok := seen[id]; ok {
			continue
		}

		seen[id] = struct{}{}

		skipped = append(skipped, model.MessageSkip{ID: id, Reason: model.MessageSkipNotFound})
	}

	return kept, skipped
}

func (m *messageStore) SaveDocuments(ctx context.Context, messageID uuid.UUID, docs []*model.MessageDocument) ([]*model.MessageDocument, error) {
	docsLen := len(docs)
	if docsLen == 0 {
		return nil, nil
	}

	var (
		fileIDs   = make([]int64, docsLen)
		fileNames = make([]string, docsLen)
		mimes     = make([]string, docsLen)
		sizes     = make([]int64, docsLen)
	)

	for i, doc := range docs {
		fileIDs[i] = doc.FileID
		fileNames[i] = doc.Name
		mimes[i] = doc.Mime
		sizes[i] = doc.Size
	}

	const query = `
		insert into im_message.message_documents (
			message_id, file_id, name, mime, size
		)
		select
			@MessageID,
			u.file_id,
			u.name,
			u.mime,
			u.size
		from unnest(
			@FileIDs::int[],
			@FileNames::text[],
			@Mimes::text[],
			@Sizes::int[]
		) as u(file_id, name, mime, size)
		returning id, message_id, file_id, name, mime, size, created_at
	`

	args := pgx.NamedArgs{
		"MessageID": messageID,
		"FileIDs":   fileIDs,
		"FileNames": fileNames,
		"Mimes":     mimes,
		"Sizes":     sizes,
	}

	rows, err := m.db.Query(ctx, query, args)
	if err != nil {
		return nil, err
	}

	savedDocuments, err := pgx.CollectRows(rows, pgx.RowToAddrOfStructByNameLax[model.MessageDocument])
	if err != nil {
		return nil, err
	}

	return savedDocuments, nil
}

func (m *messageStore) FileIDsBoundToOtherThreads(ctx context.Context, fileIDs []int64, threadID uuid.UUID) ([]int64, error) {
	if len(fileIDs) == 0 {
		return nil, nil
	}

	const query = `
		with used as (
			select d.file_id, msg.thread_id
			from im_message.message_documents d
			join im_message.messages msg on msg.id = d.message_id
			where d.file_id = any(@FileIDs::int[])
			union all
			select i.file_id, msg.thread_id
			from im_message.message_images i
			join im_message.messages msg on msg.id = i.message_id
			where i.file_id = any(@FileIDs::int[])
		)
		select file_id
		from used
		group by file_id
		having bool_and(thread_id <> @ThreadID)
	`

	args := pgx.NamedArgs{
		"FileIDs":  fileIDs,
		"ThreadID": threadID,
	}

	rows, err := m.db.Query(ctx, query, args)
	if err != nil {
		return nil, err
	}

	foreign, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, err
	}

	return foreign, nil
}

func (m *messageStore) SaveMessageLocation(ctx context.Context, msg *model.Message) (*model.Message, error) {
	if err := validateMessageForSave(msg, "postgres.message.save_message_location"); err != nil {
		return nil, err
	}

	sql, args := prepareSaveMessageLocationQuery(msg)

	rows, err := m.db.Query(ctx, sql, args)
	if err != nil {
		return nil, errors.Internal("eror querying insert location", errors.WithCause(err))
	}

	saved, err := pgx.CollectOneRow(rows, pgx.RowToAddrOfStructByNameLax[model.Message])
	if err != nil {
		return nil, errors.Internal("eror collecting saved location", errors.WithCause(err))
	}

	// Passthrough field (db:"-") is not returned by the query — carry it over so the
	// created event keeps the active bot controller. See SaveMessage.
	saved.BotControllerMemberID = msg.BotControllerMemberID

	return saved, nil
}

func prepareSaveMessageLocationQuery(msg *model.Message) (string, pgx.NamedArgs) {
	query := `
		with s as (
			update im_thread.thread set last_seq = last_seq + 1 where id = @ThreadID returning last_seq
		),
		msg_ins as (
			insert into im_message.messages
			(thread_id, domain_id, sender_id, member_id, type, body, metadata, reply_to, seq, conversation_id,
			 ` + forwardOriginColumns + `)
			select @ThreadID, @DomainID, @SenderID, @MemberID, @Type, @Body, @Metadata, @ReplyTo, s.last_seq, @ConversationID,
			 @ForwardOriginKind, @ForwardOriginSenderID, @ForwardOriginSenderName, @ForwardOriginSenderIss, @ForwardOriginSenderSub, @ForwardOriginSentAt, @ForwardFromMessageID
			from s
			returning *
		),
		location_ins as (
			insert into im_message.message_locations
			(message_id, address, latitude, longitude, name)
			values ((select id from msg_ins), @Address, @Latitude, @Longitude, @Name)
			returning *
		)
		select
			m.id,
			m.thread_id,
			m.domain_id,
			jsonb_build_object('id', m.sender_id) as "from",
			m.type,
			m.body,
			m.metadata,
			m.created_at,
			m.updated_at,
			m.seq,
			m.conversation_id,
			l.location as location
		from msg_ins m
		left join lateral (
			select to_jsonb(l) as location from location_ins l
		) l on true;
	`

	args := addForwardOriginArgs(pgx.NamedArgs{
		"ThreadID":       msg.ThreadID,
		"DomainID":       msg.DomainID,
		"SenderID":       msg.From.ID,
		"MemberID":       msg.Member.ID,
		"Type":           msg.Type,
		"Body":           msg.Body,
		"Metadata":       msg.Metadata,
		"ReplyTo":        replyToArg(msg),
		"ConversationID": msg.ConversationID,
		"Address":        msg.Location.Address,
		"Latitude":       msg.Location.Latitude,
		"Longitude":      msg.Location.Longitude,
		"Name":           msg.Location.Name,
	}, msg)

	return queryobject.CompactSQL(query), args
}

func (m *messageStore) SaveMessageContact(ctx context.Context, msg *model.Message) (*model.Message, error) {
	if err := validateMessageForSave(msg, "postgres.message.save_message_contact"); err != nil {
		return nil, err
	}

	query, args := prepareSaveMessageContactQuery(msg)

	rows, err := m.db.Query(ctx, query, args)
	if err != nil {
		return nil, errors.Internal("eror querying insert contact", errors.WithCause(err))
	}

	saved, err := pgx.CollectOneRow(rows, pgx.RowToAddrOfStructByNameLax[model.Message])
	if err != nil {
		return nil, errors.Internal("eror collecting saved contact", errors.WithCause(err))
	}

	// Passthrough field (db:"-") is not returned by the query — carry it over so the
	// created event keeps the active bot controller. See SaveMessage.
	saved.BotControllerMemberID = msg.BotControllerMemberID

	return saved, nil
}

func prepareSaveMessageContactQuery(msg *model.Message) (string, pgx.NamedArgs) {
	query := `
		with s as (
			update im_thread.thread set last_seq = last_seq + 1 where id = @ThreadID returning last_seq
		),
		msg_ins as (
			insert into im_message.messages
			(thread_id, domain_id, sender_id, member_id, type, body, metadata, reply_to, seq, conversation_id,
			 ` + forwardOriginColumns + `)
			select @ThreadID, @DomainID, @SenderID, @MemberID, @Type, @Body, @Metadata, @ReplyTo, s.last_seq, @ConversationID,
			 @ForwardOriginKind, @ForwardOriginSenderID, @ForwardOriginSenderName, @ForwardOriginSenderIss, @ForwardOriginSenderSub, @ForwardOriginSentAt, @ForwardFromMessageID
			from s
			returning *
		),
		contact_ins as (
			insert into im_message.message_contacts
			(message_id, phone_number, name, email)
			values ((select id from msg_ins), @Phone, @Name, @Email)
			returning *
		)
		select
			m.id as id,
			m.thread_id as thread_id,
			m.domain_id as domain_id,
			m.member_id as member_id,
			jsonb_build_object('id', m.sender_id) as "from",
			m.type as type,
			m.body as body,
			m.metadata as metadata,
			m.created_at as created_at,
			m.updated_at as updated_at,
			m.seq as seq,
			m.conversation_id as conversation_id,
			c.contact as contact
		from msg_ins m
		left join lateral (
			select to_jsonb(c) as contact from contact_ins c
		) c on true;
	`
	args := addForwardOriginArgs(pgx.NamedArgs{
		"ThreadID":       msg.ThreadID,
		"DomainID":       msg.DomainID,
		"SenderID":       msg.From.ID,
		"MemberID":       msg.Member.ID,
		"Type":           msg.Type,
		"Body":           msg.Body,
		"Metadata":       msg.Metadata,
		"ReplyTo":        replyToArg(msg),
		"ConversationID": msg.ConversationID,
		"Phone":          msg.Contact.PhoneNumber,
		"Name":           msg.Contact.Name,
		"Email":          msg.Contact.Email,
	}, msg)

	return queryobject.CompactSQL(query), args
}

func (m *messageStore) SaveSystemMessage(ctx context.Context, msg *model.Message) (*model.Message, error) {
	if err := validateMessageForSave(msg, "postgres.message.save_system_message"); err != nil {
		return nil, err
	}

	sql, args := prepareSaveSystemMessageQuery(msg)

	rows, err := m.db.Query(ctx, sql, args)
	if err != nil {
		return nil, errors.Internal(
			"querying insert system message",
			errors.WithCause(err),
			errors.WithID("postgres.message.save_system_message"),
		)
	}

	saved, err := pgx.CollectOneRow(rows, pgx.RowToAddrOfStructByNameLax[model.Message])
	if err != nil {
		return nil, errors.Internal(
			"collecting saved system message",
			errors.WithCause(err),
			errors.WithID("postgres.message.save_system_message"),
		)
	}

	return saved, nil
}

func prepareSaveSystemMessageQuery(msg *model.Message) (string, pgx.NamedArgs) {
	memberID := uuid.Nil
	if msg.Member != nil {
		memberID = msg.Member.ID
	}

	query := `
		with s as (
			update im_thread.thread set last_seq = last_seq + 1 where id = @ThreadID returning last_seq
		),
		msg_ins as (
			insert into im_message.messages
			(thread_id, domain_id, sender_id, member_id, type, body, metadata, seq, conversation_id)
			select @ThreadID, @DomainID, @SenderID, @MemberID, @Type, @Body, @Metadata, s.last_seq, @ConversationID
			from s
			returning *
		),
		sys_ins as (
			insert into im_message.system_messages (message_id, type, metadata)
			values ((select id from msg_ins), @SystemType, @SystemMetadata)
			returning *
		)
		select
			m.id,
			m.thread_id,
			m.domain_id,
			m.member_id,
			jsonb_build_object('id', m.sender_id) as "from",
			m.type,
			m.body,
			m.metadata,
			m.created_at,
			m.updated_at,
			m.seq,
			m.conversation_id,
			sys.system as system
		from msg_ins m
		left join lateral (
			select to_jsonb(s) as system from sys_ins s
		) sys on true
	`

	args := pgx.NamedArgs{
		"ThreadID":       msg.ThreadID,
		"DomainID":       msg.DomainID,
		"SenderID":       msg.From.ID,
		"MemberID":       memberID,
		"Type":           msg.Type,
		"Body":           msg.Body,
		"Metadata":       msg.Metadata,
		"SystemType":     msg.System.Type,
		"SystemMetadata": msg.System.Metadata,
		"ConversationID": msg.ConversationID,
	}

	return queryobject.CompactSQL(query), args
}

func (m *messageStore) SaveInteractiveMessage(ctx context.Context, msg *model.Message) (*model.Message, error) {
	if err := validateMessageForSave(msg, "postgres.message.save_interactive_message"); err != nil {
		return nil, err
	}

	sql, args := prepareSaveInteractiveMessageQuery(msg)

	rows, err := m.db.Query(ctx, sql, args)
	if err != nil {
		return nil, errors.Internal("eror querying insert interactive message", errors.WithCause(err))
	}

	saved, err := pgx.CollectOneRow(rows, pgx.RowToAddrOfStructByNameLax[model.Message])
	if err != nil {
		return nil, errors.Internal("eror collecting saved interactive message", errors.WithCause(err))
	}

	return saved, nil
}

func prepareSaveInteractiveMessageQuery(msg *model.Message) (string, pgx.NamedArgs) {
	query := `
		with s as (
			update im_thread.thread set last_seq = last_seq + 1 where id = @ThreadID returning last_seq
		),
		msg_ins as (
			insert into im_message.messages
			(thread_id, domain_id, sender_id, member_id, type, body, metadata, interactive, seq, conversation_id)
			select @ThreadID, @DomainID, @SenderID, @MemberID, @Type, @Body, @Metadata, @Interactive, s.last_seq, @ConversationID
			from s
			returning *
		),
		documents_ins as (
			insert into im_message.message_documents
			(message_id, file_id, mime, name, size)
			select
				msg.id,
				u.file_id,
				u.mime,
				u.file_name,
				u.file_size
			from  unnest (
				@DocumentsFileIDs::int[],
				@DocumentsMimes::text[],
				@DocumentsFileNames::text[],
				@DocumentsFileSizes::int[]
			) as u(file_id, mime, file_name, file_size)
			cross join msg_ins msg
			returning *
		),
		images_ins as (
			insert into im_message.message_images
			(message_id, file_id, mime, thumbnails, width, height)
			select
				msg.id,
				u.file_id,
				u.mime,
				u.thumbnails,
				u.width,
				u.height
			from unnest (
				@ImagesFileIDs::int[],
				@ImagesMimes::text[],
				@ImagesThumbnails::jsonb[],
				@ImagesWidths::int[],
				@ImagesHeights::int[]
			) as u(file_id, mime, thumbnails, width, height)
			cross join msg_ins msg
			returning *
		)
		select
			m.id as id,
			m.thread_id as thread_id,
			m.domain_id as domain_id,
			m.member_id as member_id,
			jsonb_build_object('id', m.sender_id) as "from",
			m.type as type,
			m.body as body,
			m.metadata as metadata,
			m.interactive as interactive,
			m.created_at as created_at,
			m.updated_at as updated_at,
			m.seq as seq,
			m.conversation_id as conversation_id,
			doc_ins.documents as documents,
			img_ins.images as images
		from msg_ins m
		left join lateral (
			select jsonb_agg(to_jsonb(doc)) as documents
			from documents_ins doc
			where doc.message_id = m.id
		) as doc_ins on true
		left join lateral (
			select jsonb_agg(to_jsonb(img)) as images
			from images_ins img
			where img.message_id = m.id
		) as img_ins on true;
	`

	var (
		documentsFileIDs []int
		documentsMimes   []string
		documentsNames   []string
		documentsSizes   []int
		imagesFileIDs    []int
		imagesMimes      []string
		imagesThumbnails []map[string]any
		imagesWidths     []int
		imagesHeights    []int
	)

	if msg.Documents != nil {
		for _, doc := range msg.Documents {
			documentsFileIDs = append(documentsFileIDs, int(doc.FileID))
			documentsMimes = append(documentsMimes, doc.Mime)
			documentsNames = append(documentsNames, doc.Name)
			documentsSizes = append(documentsSizes, int(doc.Size))
		}
	}

	if msg.Images != nil {
		for _, img := range msg.Images {
			imagesFileIDs = append(imagesFileIDs, int(img.FileID))
			imagesMimes = append(imagesMimes, img.Mime)
			imagesThumbnails = append(imagesThumbnails, img.Thumbnails)
			imagesWidths = append(imagesWidths, int(img.Width))
			imagesHeights = append(imagesHeights, int(img.Height))
		}
	}

	args := pgx.NamedArgs{
		"ThreadID":           msg.ThreadID,
		"DomainID":           msg.DomainID,
		"SenderID":           msg.From.ID,
		"MemberID":           msg.Member.ID,
		"Type":               msg.Type,
		"Body":               msg.Body,
		"Metadata":           msg.Metadata,
		"Interactive":        msg.Interactive,
		"ConversationID":     msg.ConversationID,
		"DocumentsFileIDs":   documentsFileIDs,
		"DocumentsMimes":     documentsMimes,
		"DocumentsFileNames": documentsNames,
		"DocumentsFileSizes": documentsSizes,
		"ImagesFileIDs":      imagesFileIDs,
		"ImagesMimes":        imagesMimes,
		"ImagesThumbnails":   imagesThumbnails,
		"ImagesWidths":       imagesWidths,
		"ImagesHeights":      imagesHeights,
	}

	return queryobject.CompactSQL(query), args
}
