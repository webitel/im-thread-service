package postgres

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/domain/shared"
)

type threadDialogStore struct {
	db Querier
}

func NewThreadDialogStore(db Querier) *threadDialogStore {
	return &threadDialogStore{
		db: db,
	}
}

type threadDialog struct {
	ID                          uuid.UUID `db:"id"`
	DomainID                    int
	CreatedAt                   time.Time
	UpdatedAt                   time.Time
	DeletedAt                   *time.Time
	InvitedBy                   *uuid.UUID       `db:"invited_by"`
	LeaveReason                 *string          `db:"leave_reason"`
	ContactID                   uuid.UUID        `db:"member_id"`
	ThreadID                    uuid.UUID        `db:"thread_id"`
	Role                        model.ThreadRole `db:"thread_role"`
	CanSendMessages             bool             `db:"can_send_messages"`
	CanAddMembers               bool             `db:"can_add_members"`
	CanChangeMembersPermissions bool             `db:"can_change_members_permissions"`
	CanRemoveMembers            bool             `db:"can_remove_members"`
	CanChangeThreadInfo         bool             `db:"can_change_thread_info"`
	CanDeleteMessages           bool             `db:"can_delete_messages"`
	Via                         *string          `db:"via"`
	QueueID                     *int64           `db:"queue_id"`
	Title                       string           `db:"title"`
	IsBot                       bool             `db:"is_bot"`
	AutoLeave                   bool             `db:"auto_leave"`
}

func (t *threadDialogStore) Create(ctx context.Context, member *model.ThreadDialogExtended) (*model.ThreadDialogExtended, error) {
	if member == nil {
		return nil, errors.InvalidArgument("new member required", errors.WithID("postgres.thread_dialog_store.create"))
	}

	if member.ThreadID == uuid.Nil {
		return nil, errors.InvalidArgument("threadID cannot be nil", errors.WithID("postgres.thread_dialog_store.create"))
	}

	if member.ContactID == uuid.Nil {
		return nil, errors.InvalidArgument("newMemberID cannot be nil", errors.WithID("postgres.thread_dialog_store.create"))
	}

	query := `
		WITH inserted_dialog AS
		(
			 INSERT INTO im_thread.thread_dialog(domain_id, member_id, thread_id, thread_role, invited_by, via, is_bot, auto_leave, queue_id)
			(SELECT domain_id, @MemberID, id, @ThreadRole, @InvitedBy, @Via, @IsBot, @AutoLeave, @QueueID FROM im_thread.thread WHERE id = @ThreadID LIMIT 1)
			RETURNING *
		),
		inserted_permissions AS
		(
			INSERT INTO im_thread.thread_permission(thread_id, thread_dialog_id, can_send_messages, can_add_members, can_change_members_permissions, can_remove_members, can_change_thread_info, can_delete_messages)
			(SELECT thread_id, id,
			@CanSendMessages,
			@CanAddMembers,
			@CanChangeMembersPermissions,
			@CanRemoveMembers,
			@CanChangeThreadInfo,
			@CanDeleteMessages
		  FROM inserted_dialog)
		  	RETURNING *
		),
		inserted_thread_direct_settings AS (
			INSERT INTO im_thread.direct_settings (thread_dialog_id, domain_id, title)
			(SELECT id, domain_id, @ThreadTitle FROM inserted_dialog)
			RETURNING *
		)

		SELECT dial.id, dial.domain_id, dial.created_at, dial.updated_at, dial.invited_by, dial.leave_reason, dial.member_id, dial.thread_id, dial.thread_role,
		dial.via, dial.queue_id, dial.is_bot, dial.auto_leave,
		perm.can_send_messages, perm.can_add_members, perm.can_change_members_permissions, perm.can_remove_members, perm.can_change_thread_info, perm.can_delete_messages,
		sett.title
		FROM inserted_dialog dial
		LEFT JOIN inserted_permissions perm ON dial.id = perm.thread_dialog_id
		LEFT JOIN inserted_thread_direct_settings sett ON dial.id = sett.thread_dialog_id
		`

	rows, err := t.db.Query(ctx, query, pgx.NamedArgs{
		"MemberID":                    member.ContactID,
		"ThreadID":                    member.ThreadID,
		"ThreadRole":                  member.ThreadRole,
		"InvitedBy":                   member.InvitedBy,
		"CanSendMessages":             member.Permissions.CanSendMessages,
		"CanAddMembers":               member.Permissions.CanAddMembers,
		"CanChangeMembersPermissions": member.Permissions.CanChangeMembersPermissions,
		"CanRemoveMembers":            member.Permissions.CanRemoveMembers,
		"CanChangeThreadInfo":         member.Permissions.CanChangeThreadInfo,
		"CanDeleteMessages":           member.Permissions.CanDeleteMessages,
		"ThreadTitle":                 member.Settings.Title,
		"Via":                         member.Via,
		"IsBot":                       member.IsBot,
		"AutoLeave":                   member.AutoLeave,
		"QueueID":                     member.QueueID,
	})
	if err != nil {
		return nil, errors.Internal("creating thread dialog", errors.WithCause(err), errors.WithID("postgres.thread_dialog_store.create"))
	}

	result, err := pgx.CollectExactlyOneRow(rows, pgx.RowToAddrOfStructByNameLax[threadDialog])
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, errors.NotFound(
				"creating thread dialog for given thread",
				errors.WithCause(err),
				errors.WithID("postgres.thread_dialog_store.create"),
				errors.WithValue("thread_id", member.ThreadID.String()),
			)
		}

		return nil, errors.Internal(
			"collecting created thread result",
			errors.WithCause(err),
			errors.WithID("postgres.thread_dialog_store.create"),
			errors.WithValue("thread_id", member.ThreadID.String()),
		)
	}

	return mapToThreadDialogExtendedModel(result)
}

func mapToThreadDialogExtendedModel(dialog *threadDialog) (*model.ThreadDialogExtended, error) {
	if dialog == nil {
		return nil, errors.InvalidArgument("thread dialog cannot be nil", errors.WithID("postgres.thread_dialog_store.map_to_thread_dialog_extended_model"))
	}

	return &model.ThreadDialogExtended{
		BaseModel: shared.BaseModel{
			ID:        dialog.ID,
			DomainID:  dialog.DomainID,
			CreatedAt: dialog.CreatedAt,
			UpdatedAt: dialog.UpdatedAt,
		},
		DeletedAt:   dialog.DeletedAt,
		InvitedBy:   dialog.InvitedBy,
		LeaveReason: dialog.LeaveReason,
		ContactID:   dialog.ContactID,
		ThreadID:    dialog.ThreadID,
		ThreadRole:  dialog.Role,
		Via:         dialog.Via,
		QueueID:     dialog.QueueID,
		Permissions: model.ThreadPermissions{
			CanSendMessages:             dialog.CanSendMessages,
			CanAddMembers:               dialog.CanAddMembers,
			CanChangeMembersPermissions: dialog.CanChangeMembersPermissions,
			CanRemoveMembers:            dialog.CanRemoveMembers,
			CanChangeThreadInfo:         dialog.CanChangeThreadInfo,
			CanDeleteMessages:           dialog.CanDeleteMessages,
		},
		Settings: model.BaseThreadSetting{
			Title: dialog.Title,
		},
		IsBot:     dialog.IsBot,
		AutoLeave: dialog.AutoLeave,
	}, nil
}

func mapToThreadDialogModel(dialog *threadDialog) (*model.ThreadDialog, error) {
	if dialog == nil {
		return nil, errors.New("thread dialog cannot be nil")
	}

	return &model.ThreadDialog{
		BaseModel: shared.BaseModel{
			ID:        dialog.ID,
			DomainID:  dialog.DomainID,
			CreatedAt: dialog.CreatedAt,
			UpdatedAt: dialog.UpdatedAt,
		},
		ContactID:   dialog.ContactID,
		DeletedAt:   dialog.DeletedAt,
		InvitedBy:   dialog.InvitedBy,
		LeaveReason: dialog.LeaveReason,
		ThreadID:    dialog.ThreadID,
		ThreadRole:  dialog.Role,
		Via:         dialog.Via,
		IsBot:       dialog.IsBot,
	}, nil
}

func (t *threadDialogStore) Delete(ctx context.Context, memberID uuid.UUID, leaveReason *string) error {
	if memberID == uuid.Nil {
		return errors.New("newMemberID cannot be nil")
	}

	// A member who already left is not removed again, so a caller that read
	// the member before taking the thread lock fails instead of announcing a
	// second leave.
	query := `UPDATE im_thread.thread_dialog
		SET deleted_at = NOW(), leave_reason = $2
		WHERE id = $1 AND deleted_at IS NULL`

	res, err := t.db.Exec(ctx, query, memberID, leaveReason)
	if err != nil {
		return err
	}

	if res.RowsAffected() == 0 {
		return errors.NotFound("no thread member found to delete", errors.WithID("postgres.thread_dialog_store.delete"))
	}

	return nil
}

func (t *threadDialogStore) AdoptUntrackedBot(ctx context.Context, threadID, newMemberID uuid.UUID) (uuid.UUID, error) {
	if threadID == uuid.Nil {
		return uuid.Nil, errors.New("threadID cannot be nil")
	}

	query := `WITH tracked AS (
			SELECT 1
			FROM im_thread.bot_control_stack
			WHERE thread_id = @ThreadID
			LIMIT 1
		),
		candidate AS (
			SELECT d.id
			FROM im_thread.thread_dialog d
			JOIN im_contact.contact c ON c.id = d.member_id
			WHERE d.thread_id = @ThreadID
			  AND d.id <> @NewMemberID
			  AND d.deleted_at IS NULL
			  AND NOT d.is_bot
			  AND c.is_bot
			  AND NOT EXISTS (SELECT 1 FROM tracked)
			ORDER BY d.created_at, d.id
			LIMIT 1
		)
		UPDATE im_thread.thread_dialog d
		SET is_bot = true, updated_at = NOW()
		FROM candidate
		WHERE d.id = candidate.id
		RETURNING d.id`

	var adopted uuid.UUID

	err := t.db.QueryRow(ctx, query, pgx.NamedArgs{
		"ThreadID":    threadID,
		"NewMemberID": newMemberID,
	}).Scan(&adopted)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, nil
		}

		return uuid.Nil, errors.Internal("adopting untracked bot", errors.WithCause(err), errors.WithID("thread_dialog_store.adopt_untracked_bot"))
	}

	return adopted, nil
}

func (t *threadDialogStore) GetQuickView(ctx context.Context, filter *model.ThreadDialogStoreFilter) ([]*model.ThreadDialog, error) {
	if filter == nil {
		return nil, errors.New("filter cannot be nil")
	}

	var (
		query = `SELECT
	-- basic thread dialog fields
		 dial.id, dial.domain_id, dial.created_at, dial.updated_at, dial.invited_by, dial.leave_reason, dial.member_id, dial.thread_id, dial.thread_role,
		 dial.is_bot, dial.via


	FROM im_thread.thread_dialog dial
	WHERE (@ThreadIDs::uuid[] IS NULL OR dial.thread_id = ANY(@ThreadIDs))
	AND (@ContactIDs::uuid[] IS NULL OR dial.member_id = ANY(@ContactIDs))
	AND (@DomainID = 0 OR dial.domain_id = @DomainID)
	AND (@IncludeDeleted OR dial.deleted_at IS NULL)

	OFFSET @Offset`
		args = pgx.NamedArgs{
			"ThreadIDs":      filter.ThreadIDs,
			"ContactIDs":     filter.ContactIDs,
			"DomainID":       filter.DomainID,
			"Offset":         filter.Offset,
			"IncludeDeleted": filter.IncludeDeleted,
		}
	)
	if filter.Limit > 0 {
		query += " LIMIT @Limit"
		args["Limit"] = filter.Limit
	}

	rows, err := t.db.Query(ctx, query, args)
	if err != nil {
		return nil, err
	}

	return collectRows(rows, mapToThreadDialogModel)
}

func (t *threadDialogStore) GetFullView(ctx context.Context, filter *model.ThreadDialogStoreFilter) ([]*model.ThreadDialogExtended, error) {
	if filter == nil {
		return nil, errors.New("filter cannot be nil")
	}

	query := `
	SELECT
	-- basic thread dialog fields
	 dial.id, dial.domain_id, dial.created_at, dial.updated_at, dial.invited_by, dial.leave_reason, dial.member_id, dial.thread_id, dial.thread_role,
	 dial.is_bot, dial.auto_leave,

	-- permissions fields
	perm.can_send_messages, perm.can_add_members, perm.can_change_members_permissions, perm.can_remove_members, perm.can_change_thread_info, perm.can_delete_messages,

	-- settings fields
	sett.title

	FROM im_thread.thread_dialog dial
	LEFT JOIN im_thread.thread_permission perm ON perm.thread_dialog_id = dial.id
	LEFT JOIN im_thread.direct_settings sett ON sett.thread_dialog_id = dial.id

	WHERE (@ThreadIDs::uuid[] IS NULL OR dial.thread_id = ANY(@ThreadIDs))
	AND (@ContactIDs::uuid[] IS NULL OR dial.member_id = ANY(@ContactIDs))
	AND (@IDS::uuid[] IS NULL OR dial.id = ANY(@IDS))
	AND (@IncludeDeleted OR dial.deleted_at IS NULL)

	OFFSET @Offset
	`

	args := pgx.NamedArgs{
		"ThreadIDs":      filter.ThreadIDs,
		"ContactIDs":     filter.ContactIDs,
		"Offset":         filter.Offset,
		"IDS":            filter.IDs,
		"IncludeDeleted": filter.IncludeDeleted,
	}

	if filter.Limit > 0 {
		query += " LIMIT @Limit"
		args["Limit"] = filter.Limit
	}

	rows, err := t.db.Query(ctx, query, args)
	if err != nil {
		// return nil, errors.Internal("failed to get full view", errors.WithCause(err))
		return nil, err
	}

	return collectRows(rows, mapToThreadDialogExtendedModel)
}

func (t *threadDialogStore) FindActorsPair(ctx context.Context, initiatorContactID, targetMemberID uuid.UUID) (*model.ThreadDialogExtended, *model.ThreadDialogExtended, error) {
	query := `
	SELECT
	-- basic thread dialog fields
	 dial.id, dial.domain_id, dial.created_at, dial.updated_at, dial.invited_by, dial.leave_reason, dial.member_id, dial.thread_id, dial.thread_role,

	-- permissions fields
	perm.can_send_messages, perm.can_add_members, perm.can_change_members_permissions, perm.can_remove_members, perm.can_change_thread_info, perm.can_delete_messages,

	-- settings fields
	sett.title

	FROM im_thread.thread_dialog dial
	LEFT JOIN im_thread.thread_permission perm ON perm.thread_dialog_id = dial.id
	LEFT JOIN im_thread.direct_settings sett ON sett.thread_dialog_id = dial.id

	WHERE dial.thread_id IN (
		SELECT dial_filter.thread_id
		FROM im_thread.thread_dialog dial_filter
		WHERE dial_filter.id = @TargetMemberID
		LIMIT 1
	)
	 AND dial.deleted_at IS NULL
	 AND (dial.member_id = @InitiatorContactID OR dial.id = @TargetMemberID)
	`

	args := pgx.NamedArgs{
		"InitiatorContactID": initiatorContactID,
		"TargetMemberID":     targetMemberID,
	}

	rows, err := t.db.Query(ctx, query, args)
	if err != nil {
		return nil, nil, err
	}

	threadDialogs, err := collectRows(rows, mapToThreadDialogExtendedModel)
	if err != nil {
		return nil, nil, err
	}

	var initiatorDialog, targetDialog *model.ThreadDialogExtended
	for _, dialog := range threadDialogs {
		if initiatorDialog != nil && targetDialog != nil {
			break
		}

		if dialog.ContactID == initiatorContactID {
			initiatorDialog = dialog
		}

		if dialog.ID == targetMemberID {
			targetDialog = dialog
		}
	}

	return initiatorDialog, targetDialog, nil
}
