package postgres

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/store"
)

type threadMergeStore struct {
	db Querier
}

var _ store.ThreadMergeStore = (*threadMergeStore)(nil)

func NewThreadMergeStore(db Querier) *threadMergeStore {
	return &threadMergeStore{db: db}
}

func (s *threadMergeStore) ListSources(ctx context.Context, domainID int, sourceContactID, targetContactID uuid.UUID) ([]*model.ThreadMergeSource, error) {
	const op = "postgres.thread_merge_store.list_sources"

	// The owner bot is the thread's owner_bot_id; a thread written without one
	// falls back to its earliest active bot member.
	const query = `
		select distinct on (d.thread_id)
			d.thread_id,
			d.id as dialog_id,
			d.deleted_at is not null as handed_over,
			t.kind,
			coalesce(ob.member_id, (
				select b.member_id
				from im_thread.thread_dialog b
				where b.thread_id = d.thread_id and b.is_bot and b.deleted_at is null
				order by b.created_at, b.id
				limit 1
			)) as bot_contact_id
		from im_thread.thread_dialog d
		join im_thread.thread t on t.id = d.thread_id
		left join im_thread.thread_dialog ob on ob.id = t.owner_bot_id and ob.thread_id = t.id
		where d.member_id = @SourceID
			and d.domain_id = @DomainID
			and not d.is_bot
			and d.thread_role = @Owner
			and (
				d.deleted_at is null
				or (
					d.leave_reason = @HandedOverReason
					and exists (
						select 1 from im_thread.thread_dialog td
						where td.thread_id = d.thread_id
							and td.member_id = @TargetID
							and td.deleted_at is null
					)
				)
			)
		order by d.thread_id, (d.deleted_at is null) desc, d.created_at desc`

	rows, err := s.db.Query(ctx, query, pgx.NamedArgs{
		"SourceID":         sourceContactID,
		"TargetID":         targetContactID,
		"DomainID":         domainID,
		"Owner":            model.RoleOwner,
		"HandedOverReason": model.LeaveReasonIdentityLinked,
	})
	if err != nil {
		return nil, errors.Internal("listing merge sources", errors.WithCause(err), errors.WithID(op))
	}

	sources, err := pgx.CollectRows(rows, pgx.RowToAddrOfStructByName[model.ThreadMergeSource])
	if err != nil {
		return nil, errors.Internal("collecting merge sources", errors.WithCause(err), errors.WithID(op))
	}

	return sources, nil
}

func (s *threadMergeStore) FindDialog(ctx context.Context, threadID, contactID uuid.UUID) (*model.ThreadDialogExtended, error) {
	const op = "postgres.thread_merge_store.find_dialog"

	const query = `
		select
			dial.id, dial.domain_id, dial.created_at, dial.updated_at, dial.deleted_at, dial.invited_by, dial.leave_reason,
			dial.member_id, dial.thread_id, dial.thread_role, dial.via, dial.queue_id, dial.is_bot, dial.auto_leave,
			coalesce(perm.can_send_messages, false) as can_send_messages,
			coalesce(perm.can_add_members, false) as can_add_members,
			coalesce(perm.can_change_members_permissions, false) as can_change_members_permissions,
			coalesce(perm.can_remove_members, false) as can_remove_members,
			coalesce(perm.can_change_thread_info, false) as can_change_thread_info,
			coalesce(perm.can_delete_messages, false) as can_delete_messages,
			coalesce(sett.title, '') as title
		from im_thread.thread_dialog dial
		left join im_thread.thread_permission perm on perm.thread_dialog_id = dial.id
		left join im_thread.direct_settings sett on sett.thread_dialog_id = dial.id
		where dial.thread_id = @ThreadID
			and dial.member_id = @ContactID
			and dial.deleted_at is null
		order by dial.created_at desc
		limit 1`

	rows, err := s.db.Query(ctx, query, pgx.NamedArgs{"ThreadID": threadID, "ContactID": contactID})
	if err != nil {
		return nil, errors.Internal("finding membership", errors.WithCause(err), errors.WithID(op))
	}

	dialogs, err := collectRows(rows, mapToThreadDialogExtendedModel)
	if err != nil {
		return nil, errors.Internal("collecting membership", errors.WithCause(err), errors.WithID(op))
	}

	if len(dialogs) == 0 {
		return nil, nil //nolint:nilnil // no active membership is not an error
	}

	return dialogs[0], nil
}

func (s *threadMergeStore) ListAbsorbable(ctx context.Context, domainID int, survivorThreadID, targetContactID, botContactID uuid.UUID) ([]uuid.UUID, error) {
	const op = "postgres.thread_merge_store.list_absorbable"

	const query = `
		select distinct d.thread_id
		from im_thread.thread_dialog d
		join im_thread.thread t on t.id = d.thread_id and t.kind = @Direct
		where d.member_id = @TargetID
			and d.domain_id = @DomainID
			and d.deleted_at is null
			and not d.is_bot
			and d.thread_role = @Owner
			and d.thread_id <> @SurvivorID
			and exists (
				select 1 from im_thread.thread_dialog b
				where b.thread_id = d.thread_id
					and b.member_id = @BotID
					and b.deleted_at is null
			)
			and not exists (
				select 1 from im_thread.thread_merge m
				where m.absorbed_thread_id = d.thread_id
			)
		order by d.thread_id`

	rows, err := s.db.Query(ctx, query, pgx.NamedArgs{
		"TargetID":   targetContactID,
		"DomainID":   domainID,
		"SurvivorID": survivorThreadID,
		"BotID":      botContactID,
		"Owner":      model.RoleOwner,
		"Direct":     model.ThreadDirect,
	})
	if err != nil {
		return nil, errors.Internal("listing absorbable threads", errors.WithCause(err), errors.WithID(op))
	}

	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, errors.Internal("collecting absorbable threads", errors.WithCause(err), errors.WithID(op))
	}

	return ids, nil
}

func (s *threadMergeStore) CopyMemberState(ctx context.Context, fromDialogID, toDialogID uuid.UUID) error {
	const op = "postgres.thread_merge_store.copy_member_state"

	const horizons = `
		update im_thread.thread_dialog dst
		set last_read_seq = src.last_read_seq,
			last_delivered_seq = src.last_delivered_seq,
			last_read_message_id = src.last_read_message_id,
			last_delivered_message_id = src.last_delivered_message_id,
			unread_count = src.unread_count,
			updated_at = now()
		from im_thread.thread_dialog src
		where src.id = @FromID and dst.id = @ToID`

	if _, err := s.db.Exec(ctx, horizons, pgx.NamedArgs{"FromID": fromDialogID, "ToID": toDialogID}); err != nil {
		return errors.Internal("copying member horizons", errors.WithCause(err), errors.WithID(op))
	}

	const settings = `
		update im_thread.direct_settings dst
		set title = src.title, updated_at = now()
		from im_thread.direct_settings src
		where src.thread_dialog_id = @FromID and dst.thread_dialog_id = @ToID`

	if _, err := s.db.Exec(ctx, settings, pgx.NamedArgs{"FromID": fromDialogID, "ToID": toDialogID}); err != nil {
		return errors.Internal("copying member settings", errors.WithCause(err), errors.WithID(op))
	}

	return nil
}

func (s *threadMergeStore) CopyTags(ctx context.Context, fromThreadID, fromContactID, toThreadID, toContactID uuid.UUID) error {
	const query = `
		insert into im_thread.thread_tag (thread_id, contact_id, tag)
		select @ToThreadID, @ToContactID, tag
		from im_thread.thread_tag
		where thread_id = @FromThreadID and contact_id = @FromContactID
		on conflict (thread_id, contact_id, tag) do nothing`

	if _, err := s.db.Exec(ctx, query, pgx.NamedArgs{
		"FromThreadID":  fromThreadID,
		"FromContactID": fromContactID,
		"ToThreadID":    toThreadID,
		"ToContactID":   toContactID,
	}); err != nil {
		return errors.Internal("copying thread tags", errors.WithCause(err), errors.WithID("postgres.thread_merge_store.copy_tags"))
	}

	return nil
}

func (s *threadMergeStore) MergeThreadData(ctx context.Context, absorbedThreadID, survivorThreadID uuid.UUID) error {
	const op = "postgres.thread_merge_store.merge_thread_data"

	args := pgx.NamedArgs{"AbsorbedID": absorbedThreadID, "SurvivorID": survivorThreadID}

	if err := s.mergeVariables(ctx, absorbedThreadID, survivorThreadID); err != nil {
		return err
	}

	// Only a survivor without any binding takes the CRM contact: a source set
	// with no contact is an operator's "no contact" and must stay.
	const crmContact = `
		update im_thread.thread s
		set crm_contact_id = a.crm_contact_id,
			crm_contact_source = a.crm_contact_source,
			updated_at = now()
		from im_thread.thread a
		where a.id = @AbsorbedID
			and s.id = @SurvivorID
			and a.crm_contact_id is not null
			and s.crm_contact_id is null
			and s.crm_contact_source is null`

	if _, err := s.db.Exec(ctx, crmContact, args); err != nil {
		return errors.Internal("merging thread crm contact", errors.WithCause(err), errors.WithID(op))
	}

	const candidates = `
		insert into im_thread.thread_contact_candidate (thread_id, domain_id, crm_contact_id, trust, reasons)
		select @SurvivorID, c.domain_id, c.crm_contact_id, c.trust, c.reasons
		from im_thread.thread_contact_candidate c
		where c.thread_id = @AbsorbedID
		on conflict (thread_id, crm_contact_id) do nothing`

	if _, err := s.db.Exec(ctx, candidates, args); err != nil {
		return errors.Internal("merging thread contact candidates", errors.WithCause(err), errors.WithID(op))
	}

	return nil
}

// mergeVariables carries the thread-level variables and those of the
// conversation closed by this merge; survivor keys win in both.
func (s *threadMergeStore) mergeVariables(ctx context.Context, absorbedThreadID, survivorThreadID uuid.UUID) error {
	const op = "postgres.thread_merge_store.merge_variables"

	args := pgx.NamedArgs{
		"AbsorbedID": absorbedThreadID,
		"SurvivorID": survivorThreadID,
		"Reason":     model.ConversationCloseReasonThreadMerged,
	}

	// Survivor keys win: the absorbed variables only fill the gaps.
	const variables = `
		insert into im_thread.thread_variables (thread_id, variables)
		select @SurvivorID, a.variables
		from im_thread.thread_variables a
		where a.thread_id = @AbsorbedID and a.conversation_id is null
		on conflict (thread_id, conversation_id) do update
		set variables = excluded.variables || im_thread.thread_variables.variables`

	if _, err := s.db.Exec(ctx, variables, args); err != nil {
		return errors.Internal("merging thread variables", errors.WithCause(err), errors.WithID(op))
	}

	// Only the conversation closed by this merge continues: it lands on the
	// survivor's open one, and without an open one nothing is carried over.
	const conversations = `
		insert into im_thread.thread_variables (thread_id, conversation_id, variables)
		select @SurvivorID, t.id, a.variables
		from (
			select v.variables
			from im_thread.conversation c
			join im_thread.thread_variables v on v.conversation_id = c.id
			where c.thread_id = @AbsorbedID and c.close_reason = @Reason
			order by c.closed_at desc, c.id desc
			limit 1
		) a
		join im_thread.conversation t on t.thread_id = @SurvivorID and t.closed_at is null
		on conflict (thread_id, conversation_id) do update
		set variables = excluded.variables || im_thread.thread_variables.variables`

	if _, err := s.db.Exec(ctx, conversations, args); err != nil {
		return errors.Internal("merging conversation variables", errors.WithCause(err), errors.WithID(op))
	}

	return nil
}

func (s *threadMergeStore) Record(ctx context.Context, merge *model.ThreadMerge) error {
	if merge == nil {
		return errors.InvalidArgument("merge is required", errors.WithID("postgres.thread_merge_store.record"))
	}

	const query = `
		insert into im_thread.thread_merge (absorbed_thread_id, survivor_thread_id, domain_id, source_contact_id, target_contact_id)
		values (@AbsorbedID, @SurvivorID, @DomainID, @SourceID, @TargetID)
		on conflict (absorbed_thread_id) do nothing`

	if _, err := s.db.Exec(ctx, query, pgx.NamedArgs{
		"AbsorbedID": merge.AbsorbedThreadID,
		"SurvivorID": merge.SurvivorThreadID,
		"DomainID":   merge.DomainID,
		"SourceID":   merge.SourceContactID,
		"TargetID":   merge.TargetContactID,
	}); err != nil {
		return errors.Internal("recording thread merge", errors.WithCause(err), errors.WithID("postgres.thread_merge_store.record"))
	}

	return nil
}

func (s *threadMergeStore) ListAbsorbed(ctx context.Context, survivorThreadID, targetContactID uuid.UUID) ([]uuid.UUID, error) {
	const op = "postgres.thread_merge_store.list_absorbed"

	const query = `
		select absorbed_thread_id
		from im_thread.thread_merge
		where survivor_thread_id = @SurvivorID and target_contact_id = @TargetID
		order by merged_at, absorbed_thread_id`

	rows, err := s.db.Query(ctx, query, pgx.NamedArgs{"SurvivorID": survivorThreadID, "TargetID": targetContactID})
	if err != nil {
		return nil, errors.Internal("listing absorbed threads", errors.WithCause(err), errors.WithID(op))
	}

	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, errors.Internal("collecting absorbed threads", errors.WithCause(err), errors.WithID(op))
	}

	return ids, nil
}
