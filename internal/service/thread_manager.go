package service

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/event"
	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/domain/shared"
	"github.com/webitel/im-thread-service/internal/service/dto"
	"github.com/webitel/im-thread-service/internal/store"
	queryobject "github.com/webitel/im-thread-service/internal/store/query_object"
	"github.com/webitel/im-thread-service/internal/utils"
)

var (
	errNotThreadMemberError        = errors.New("member is not part of thread")
	memberAddedSystemMessageType   = "member_added"
	memberRemovedSystemMessageType = "member_removed"
)

func errThreadNotReadable(id string) error {
	return errors.Forbidden("thread does not exist or you are not a member", errors.WithID(id))
}

const (
	memberTransferedSystemMessageType = "transferred"
	memberTransferedLeaveReason       = "transferred"

	// identityLinkedSystemMessageType is written in the survivor thread when a
	// guest's membership is handed over to the authenticated contact it was
	// linked to (MergeContactThreads). Deliberately not member_removed or
	// transferred: call_center cancels the client session on those.
	identityLinkedSystemMessageType = "identity_linked"
	// threadMergedSystemMessageType is written in a thread absorbed into the
	// survivor; metadata carries survivor_thread_id.
	threadMergedSystemMessageType = "thread_merged"
)

type (
	ThreadManagementService struct {
		uow            store.UnitOfWork
		logger         *slog.Logger
		privacyChecker ThreadPrivacyChecker
		contactInfo    ContactInfoProvider
		providers      ProvidersAdapter
		tagHooks       ThreadTagHooks
		refs           *ReferenceCache
		contactIDs     ThreadContactIdentifier
	}

	// ThreadContactIdentifier is the contact identification a thread change
	// starts: the channel search of a new thread and the enrichment link of
	// the CRM contact an operator chose. Both run in the background.
	ThreadContactIdentifier interface {
		IdentifyNewThread(ctx context.Context, threadID uuid.UUID, domainID int)
		LinkChosenContact(ctx context.Context, threadID uuid.UUID, domainID int, crmContactID string)
	}

	ThreadPrivacyChecker interface {
		CanInvite(ctx context.Context, initiatorID, targetID uuid.UUID) error
		CanSend(ctx context.Context, senderID, recipientID uuid.UUID) error
	}

	ContactInfoProvider interface {
		IsBot(ctx context.Context, contactID uuid.UUID, domainID int) (bool, error)
		GetSub(ctx context.Context, contactID uuid.UUID, domainID int) (*int64, error)
		// IsOperator reports whether the contact is a Webitel user (operator).
		IsOperator(ctx context.Context, contactID uuid.UUID, domainID int) (bool, error)
	}

	ThreadEvent interface {
		event.Outboxer

		Topic() string
		MustBeThreadEvent()
	}
)

// NewThreadService returns a new thread manager, given a unit of work.
func NewThreadService(
	logger *slog.Logger,
	uow store.UnitOfWork,
	privacyChecker ThreadPrivacyChecker,
	contactInfo ContactInfoProvider,
	providers ProvidersAdapter,
	tagHooks ThreadTagHooks,
	refs *ReferenceCache,
	contactIDs ThreadContactIdentifier,
) *ThreadManagementService {
	if logger == nil {
		logger = slog.Default()
	}

	return &ThreadManagementService{
		uow:            uow,
		logger:         logger.With(slog.String("component", "thread")),
		privacyChecker: privacyChecker,
		contactInfo:    contactInfo,
		providers:      providers,
		tagHooks:       tagHooks,
		refs:           refs,
		contactIDs:     contactIDs,
	}
}

func (t *ThreadManagementService) log() *slog.Logger {
	if t.logger != nil {
		return t.logger
	}

	return slog.Default()
}

func (t *ThreadManagementService) Get(ctx context.Context, req *dto.ThreadGetRequest) (*model.Thread, error) {
	if req.CallerID != uuid.Nil {
		ok, err := t.uow.ThreadPreviews().CanRead(ctx, req.ID, req.CallerID, req.DomainID)
		if err != nil {
			return nil, err
		}

		if !ok {
			return nil, errThreadNotReadable("service.thread_manager.get.not_allowed")
		}
	}

	query := queryobject.NewThreadQueryObject().
		WithIDFilter(req.ID).
		WithDomainIDFilter(req.DomainID).
		WithQueueOwner(req.CallerID).
		WithFields(req.Fields)

	thread, err := t.uow.ThreadStore().Get(ctx, query)
	if err != nil {
		// If CallerID is set and store returns NotFound, treat as forbidden
		if req.CallerID != uuid.Nil && errors.Code(err) == codes.NotFound {
			return nil, errThreadNotReadable("service.thread_manager.get.not_allowed")
		}

		t.log().Error("getting thread", "operation", "service.thread_manager.get", "id", req.ID, "err", err)

		return nil, err
	}

	t.enrichReadStates(ctx, req.CallerID, firstDomainID([]int{req.DomainID}), []*model.Thread{thread})

	return thread, nil
}

func (t *ThreadManagementService) Search(ctx context.Context, searchRequest *dto.ThreadSearchRequest) (model.Page[*model.Thread], error) {
	var page model.Page[*model.Thread]

	if searchRequest == nil {
		return page, errors.New("search request cannot be nil")
	}

	if searchRequest.SelfID == uuid.Nil {
		return page, errors.InvalidArgument("self_id is required", errors.WithID("service.thread_manager.search"))
	}

	if searchRequest.SystemCall && len(searchRequest.DomainIDs) == 0 {
		return page, errors.InvalidArgument("domain is required", errors.WithID("service.thread_manager.search"))
	}

	cursor := searchRequest.Cursor

	query := queryobject.NewThreadQueryObject().
		WithCaller(searchRequest.SelfID).
		WithSubject().
		WithFields(searchRequest.Fields).
		WithIDFilter(searchRequest.IDs...).
		WithDomainIDFilter(searchRequest.DomainIDs...).
		WithKindFilter(searchRequest.Kinds...).
		WithOwnerFilter(searchRequest.Owners...)

	if searchRequest.QScope == model.ThreadSearchQueryScopeCounterparts {
		query = query.WithCounterpartsSearchFilter(searchRequest.Q)
	} else {
		query = query.WithSearchFilter(searchRequest.Q)
	}

	query = query.
		WithLimit(searchRequest.Size).
		WithKeyset(searchRequest.Sort, cursor).
		WithoutDeletedAtFilter().
		WithTagsFilter(searchRequest.SelfID, searchRequest.Tags...).
		WithExcludeTagsFilter(searchRequest.SelfID, searchRequest.ExcludeTags...).
		WithUnreadFilter(searchRequest.SelfID, searchRequest.Unread).
		WithQueuedFilter(searchRequest.SelfID, searchRequest.Queued)

	if err := query.ValidateKeyset(); err != nil {
		return page, err
	}

	if cursor == nil {
		query = query.WithOffset(searchRequest.Page)
	}

	if searchRequest.SystemCall {
		query = query.WithAnyDialogScope().
			WithAllMembersFilter(searchRequest.ContactIDs...).
			WithAllParticipantsFilter(searchRequest.DomainIDs, searchRequest.Participants...)
	} else {
		switch {
		case len(searchRequest.ContactIDs) > 0:
			query = query.WithSharedMembersFilter(searchRequest.SelfID, searchRequest.ContactIDs...)
		case len(searchRequest.Participants) == 0:
			query = query.WithContactIDFilter(searchRequest.SelfID)
		}

		if len(searchRequest.Participants) > 0 {
			query = query.WithParticipantsFilter(searchRequest.SelfID, searchRequest.DomainIDs, searchRequest.Participants...)
		}
	}

	threads, err := t.uow.ThreadStore().Search(ctx, query)
	if err != nil {
		t.log().Error("searching threads", "operation", "service.thread_manager.search", "err", err)

		return page, err
	}

	page.HasNext, page.Items = utils.ProcessPagination(searchRequest.Size, threads)

	if page.HasNext && len(page.Items) > 0 {
		page.NextCursor = query.NextCursor(page.Items[len(page.Items)-1])
	}

	t.enrichUnread(ctx, searchRequest.SelfID, firstDomainID(searchRequest.DomainIDs), page.Items)
	t.enrichTags(ctx, searchRequest.SelfID, page.Items)
	t.enrichReadStates(ctx, searchRequest.SelfID, firstDomainID(searchRequest.DomainIDs), page.Items)

	return page, nil
}

// threadIDsOf collects thread ids, preserving order for enrichment lookups.
func threadIDsOf(threads []*model.Thread) []uuid.UUID {
	ids := make([]uuid.UUID, len(threads))
	for i, th := range threads {
		ids[i] = th.ID
	}

	return ids
}

// enrichUnread fills UnreadCount; failure is logged and threads keep zero count.
func (t *ThreadManagementService) enrichUnread(ctx context.Context, selfID uuid.UUID, domainID int32, threads []*model.Thread) {
	if selfID == uuid.Nil || len(threads) == 0 {
		return
	}

	threadIDs := threadIDsOf(threads)

	counts, err := t.uow.MessageStatuses().ReadUnread(ctx, domainID, selfID, threadIDs)
	if err != nil {
		t.log().Error("counting unread messages", "operation", "service.thread_manager.enrich_unread", "err", err)

		return
	}

	for _, th := range threads {
		th.UnreadCount = counts[th.ID]
	}
}

// enrichTags fills Tags on each thread with the requesting contact's own
// tags. Auxiliary like enrichUnread: a failure is logged and threads keep an
// empty tag list rather than failing the whole search. Keyed by
// ThreadID, not ID (see model.Thread.ThreadID).
func (t *ThreadManagementService) enrichTags(ctx context.Context, callerID uuid.UUID, threads []*model.Thread) {
	if callerID == uuid.Nil || len(threads) == 0 {
		return
	}

	threadIDs := make([]uuid.UUID, len(threads))
	for i, th := range threads {
		threadIDs[i] = th.ThreadID
	}

	tagsByThread, err := t.uow.ThreadTagStore().ListForContact(ctx, callerID, threadIDs)
	if err != nil {
		t.log().Error("listing thread tags", "operation", "service.thread_manager.enrich_tags", "err", err)

		return
	}

	for _, th := range threads {
		th.Tags = tagsByThread[th.ThreadID]
	}
}

// enrichReadStates fills per-member delivery/read horizons on each thread.
// Failures are logged; threads keep empty states rather than failing search.
func (t *ThreadManagementService) enrichReadStates(ctx context.Context, selfID uuid.UUID, domainID int32, threads []*model.Thread) {
	if selfID == uuid.Nil || len(threads) == 0 {
		return
	}

	threadIDs := threadIDsOf(threads)

	states, err := t.uow.MessageStatuses().ReadMemberStates(ctx, domainID, selfID, threadIDs)
	if err != nil {
		t.log().Error("reading thread member states", "operation", "service.thread_manager.enrich_read_states", "err", err)

		return
	}

	for _, th := range threads {
		th.ReadStates = states[th.ID]
	}
}

// GetUnreadSummary returns the participant's unread totals across all chats.
func (t *ThreadManagementService) GetUnreadSummary(ctx context.Context, req *dto.UnreadSummaryRequest) (model.UnreadSummary, error) {
	if req == nil || req.SelfID == uuid.Nil {
		return model.UnreadSummary{}, errors.InvalidArgument("self id is required", errors.WithID("service.thread_manager.unread_summary"))
	}

	return t.uow.MessageStatuses().UnreadSummary(ctx, req.DomainID, req.SelfID)
}

func (t *ThreadManagementService) GetCounters(ctx context.Context, req *dto.ThreadCountersRequest) (model.ThreadCounters, error) {
	if req == nil || req.SelfID == uuid.Nil {
		return model.ThreadCounters{}, errors.InvalidArgument("self id is required", errors.WithID("service.thread_manager.counters"))
	}

	return t.uow.ThreadStore().Counters(ctx, model.ThreadCountersQuery{
		DomainID:   req.DomainID,
		MemberID:   req.SelfID,
		Kinds:      req.Kinds,
		SnoozedTag: SnoozedTag,
	})
}

func firstDomainID(ids []int) int32 {
	if len(ids) > 0 {
		return int32(ids[0])
	}

	return 0
}

func (t *ThreadManagementService) SearchLeft(ctx context.Context, req *dto.SearchLeftRequest) ([]*model.Thread, error) {
	if req == nil {
		return nil, errors.InvalidArgument("request cannot be nil", errors.WithID("service.thread_manager."))
	}

	if req.MemberID == uuid.Nil {
		return nil, errors.InvalidArgument("member_id is required")
	}

	query := queryobject.NewSearchLeftQueryObject(req.MemberID).
		WithFields(req.Fields).
		WithDomainIDFilter(req.DomainID).
		WithKindFilter(req.Kinds...).
		WithTagsFilter(req.MemberID, req.Tags...).
		WithIDsFilter(req.IDs...).
		WithLimit(req.Size).
		WithSort(req.Sort).
		WithOffset(req.Page)

	if req.QScope == model.ThreadSearchQueryScopeCounterparts {
		query = query.WithCounterpartsSearchFilter(req.Q)
	} else {
		query = query.WithSearchFilter(req.Q)
	}

	threads, err := t.uow.ThreadStore().SearchLeft(ctx, query)
	if err != nil {
		return nil, err
	}

	t.enrichTags(ctx, req.MemberID, threads)

	return threads, nil
}

func (t *ThreadManagementService) findAddMemberActors(ctx context.Context, threadID, initiatorContactID, targetContactID uuid.UUID) (*model.ThreadDialogExtended, *model.ThreadDialogExtended, error) {
	actionActors, err := t.uow.ThreadDialogStore().GetFullView(ctx, &model.ThreadDialogStoreFilter{
		ThreadIDs:  []uuid.UUID{threadID},
		ContactIDs: []uuid.UUID{initiatorContactID, targetContactID},
	})
	if err != nil {
		return nil, nil, err
	}

	var initiatorActor, targetActor *model.ThreadDialogExtended
	for _, actor := range actionActors {
		if initiatorActor != nil && targetActor != nil {
			break
		}

		if actor.ContactID == initiatorContactID {
			initiatorActor = actor
		}

		if actor.ContactID == targetContactID {
			targetActor = actor
		}
	}

	return initiatorActor, targetActor, nil
}

func (t *ThreadManagementService) AddMember(ctx context.Context, req *dto.AddMemberRequest) (uuid.UUID, error) {
	return t.addMemberToChat(ctx, req, nil)
}

// addMemberToChat adds a member and publishes the member-added system message, member.joined
// and the bot-control handover. beforeCreate, when set, runs inside the same transaction
// right after the thread row lock and before the member row is created; an error from it
// rolls the whole addition back.
func (t *ThreadManagementService) addMemberToChat(ctx context.Context, req *dto.AddMemberRequest, beforeCreate func(ctx context.Context, uow store.UnitOfWork) error) (uuid.UUID, error) {
	if req == nil {
		return uuid.Nil, errors.New("add member request cannot be nil")
	}

	initiator, target, err := t.findAddMemberActors(ctx, req.ThreadID, req.InitiatorContactID, req.NewMemberContactID)
	if err != nil {
		return uuid.Nil, errors.New("failed to find actors", errors.WithCause(err))
	}

	if target != nil {
		return uuid.Nil, errors.New("target member is already part of the thread", errors.WithCode(codes.AlreadyExists), errors.WithID("service.thread_manager.thread_manager"))
	}

	var (
		titleForTarget = "New thread"
		invitedBy      *uuid.UUID
		domainID       = req.DomainID
	)
	if initiator != nil {
		domainID = initiator.DomainID
	}

	// System calls (trusted orchestrators) skip membership/permission checks but
	// still carry an initiator contact for sender attribution. Regular user calls
	// carry an initiator and are always verified.
	if !req.SystemCall && req.InitiatorContactID != uuid.Nil {
		err = t.verifyAddMember(ctx, initiator, req.NewMemberContactID, req.NewMemberRole)
		if err != nil {
			return uuid.Nil, err
		}

		if initiator != nil {
			titleForTarget = initiator.Settings.Title
			invitedBy = &initiator.ID
		}
	}

	if !req.IsBot {
		req.IsBot = t.peerIsBot(ctx, req.NewMemberContactID, domainID)
	}

	rolePermissions, err := getDefaultPermissionsByRole(req.NewMemberRole)
	if err != nil {
		return uuid.Nil, err
	}

	var (
		newMember      *model.ThreadDialogExtended
		systemMessages []*model.Message
	)

	t.refreshQueue(ctx, domainID, req.Queue)

	err = t.uow.WithinTransaction(ctx, func(ctx context.Context, uow store.UnitOfWork) error {
		// Lock order thread -> thread_dialog, same as Send.
		if err := uow.ThreadStore().LockForUpdate(ctx, req.ThreadID); err != nil {
			return err
		}

		if beforeCreate != nil {
			if err := beforeCreate(ctx, uow); err != nil {
				return err
			}
		}

		newMember, err = uow.ThreadDialogStore().Create(ctx, &model.ThreadDialogExtended{
			BaseModel: shared.BaseModel{
				DomainID:  domainID,
				CreatedAt: time.Now().UTC(),
				UpdatedAt: time.Now().UTC(),
			},
			ThreadID:    req.ThreadID,
			ContactID:   req.NewMemberContactID,
			ThreadRole:  req.NewMemberRole,
			InvitedBy:   invitedBy,
			Permissions: *rolePermissions,
			IsBot:       req.IsBot,
			AutoLeave:   req.IsBot && resolveAutoLeave(req.AutoLeave),
			QueueID:     queueIDOf(req.Queue),
			Settings: model.BaseThreadSetting{
				Title: titleForTarget,
			},
		})
		if err != nil {
			return err
		}

		eventReceivers, err := uow.ThreadDialogStore().GetQuickView(ctx, &model.ThreadDialogStoreFilter{
			ThreadIDs: []uuid.UUID{req.ThreadID},
		})
		if err != nil {
			return errors.Internal("search of members failed", errors.WithCause(err))
		}

		systemMessage, err := t.sendAddMemberSystemMessage(ctx, uow, &addMemberEventArgs{
			initiator:          initiator,
			initiatorContactID: req.InitiatorContactID,
			newMember:          newMember,
			receivers:          eventReceivers,
			threadID:           req.ThreadID,
			domainID:           newMember.DomainID,
		})
		if err != nil {
			return errors.Internal("failed to send system message", errors.WithCause(err))
		}

		systemMessages = append(systemMessages, systemMessage)

		if req.IsBot {
			if err = t.adoptUntrackedBot(ctx, uow, req.ThreadID, newMember.ID); err != nil {
				return err
			}

			t.log().DebugContext(ctx, "bot member added: pushing bot control stack",
				"thread_id", req.ThreadID,
				"member_id", newMember.ID,
				"reason", model.BotControlReasonTransfer,
			)

			pushResult, pushErr := uow.BotControl().Push(ctx, model.BotControlTransition{
				ThreadID:    req.ThreadID,
				NewMemberID: newMember.ID,
				Reason:      model.BotControlReasonTransfer,
				TriggeredBy: invitedBy,
			})
			if pushErr != nil {
				t.log().ErrorContext(ctx, "failed to push bot control stack",
					"thread_id", req.ThreadID,
					"member_id", newMember.ID,
					"err", pushErr,
				)

				return errors.Internal("failed to push bot control", errors.WithCause(pushErr))
			}

			t.log().DebugContext(ctx, "bot control stack pushed",
				"thread_id", req.ThreadID,
				"member_id", newMember.ID,
				"prev_member_id", pushResult.Prev,
			)

			prev := pushResult.Prev
			newPos := positionAfterPush(prev)

			if err = t.publishBotControlGranted(ctx, uow, newMember, prev, newPos, model.BotControlReasonTransfer, false); err != nil {
				return err
			}
		} else if model.IsAgent(false, req.NewMemberRole) {
			if err = t.releaseControlToAgent(ctx, uow, req.ThreadID, newMember.DomainID); err != nil {
				return err
			}
		}

		return nil
	})
	if err != nil {
		return uuid.Nil, err
	}

	t.dispatchSystemMessages(ctx, systemMessages)

	return newMember.ID, nil
}

func (t *ThreadManagementService) Transfer(ctx context.Context, req *dto.TransferThreadRequest) (uuid.UUID, error) {
	if req == nil {
		return uuid.Nil, errors.New("transfer request cannot be nil")
	}

	if req.InitiatorContactID == uuid.Nil {
		return uuid.Nil, errors.InvalidArgument("initiator contact id cannot be nil")
	}

	initiator, target, err := t.findAddMemberActors(ctx, req.ThreadID, req.InitiatorContactID, req.NewMemberContactID)
	if err != nil {
		return uuid.Nil, errors.New("failed to find actors", errors.WithCause(err))
	}

	if initiator == nil {
		return uuid.Nil, errors.NotFound("thread not found or initiator does not have permission", errors.WithCause(errNotThreadMemberError))
	}

	if target != nil {
		return uuid.Nil, errors.New("target member is already part of the thread", errors.WithCode(codes.AlreadyExists), errors.WithID("service.thread_manager.transfer"))
	}

	rolePermissions, err := getDefaultPermissionsByRole(req.NewMemberRole)
	if err != nil {
		return uuid.Nil, err
	}

	if initiator.ThreadRole == req.NewMemberRole { // inherit permissions if roles are the same
		rolePermissions = &initiator.Permissions
	}

	err = t.verifyAddMember(ctx, initiator, req.NewMemberContactID, req.NewMemberRole)
	if err != nil {
		return uuid.Nil, err
	}

	var (
		newMemberID    uuid.UUID
		systemMessages []*model.Message
	)

	// The new agent receives the thread through req.Queue only; the initiator's queue is not inherited.
	t.refreshQueue(ctx, initiator.DomainID, req.Queue)

	err = t.uow.WithinTransaction(ctx, func(ctx context.Context, uow store.UnitOfWork) error {
		// Lock order thread -> thread_dialog, same as Send.
		if err := uow.ThreadStore().LockForUpdate(ctx, req.ThreadID); err != nil {
			return err
		}

		now := time.Now().UTC()

		newMember, err := uow.ThreadDialogStore().Create(ctx, &model.ThreadDialogExtended{
			BaseModel: shared.BaseModel{
				DomainID:  initiator.DomainID,
				CreatedAt: now,
				UpdatedAt: now,
			},
			ThreadID:    req.ThreadID,
			ContactID:   req.NewMemberContactID,
			ThreadRole:  req.NewMemberRole,
			InvitedBy:   &initiator.ID,
			Permissions: *rolePermissions,
			IsBot:       req.TargetIsBot,
			AutoLeave:   req.TargetIsBot && resolveAutoLeave(req.AutoLeave),
			QueueID:     queueIDOf(req.Queue),
			Settings: model.BaseThreadSetting{
				Title: initiator.Settings.Title,
			},
		})
		if err != nil {
			return err
		}

		transferReason := memberTransferedLeaveReason
		if err = uow.ThreadDialogStore().Delete(ctx, initiator.ID, &transferReason); err != nil {
			return err
		}

		if err = t.tagHooks.OnMemberLeft(ctx, uow, req.ThreadID, initiator.ContactID); err != nil {
			return err
		}

		eventReceivers, err := uow.ThreadDialogStore().GetQuickView(ctx, &model.ThreadDialogStoreFilter{
			ThreadIDs:      []uuid.UUID{req.ThreadID},
			IncludeDeleted: false,
		})
		if err != nil {
			return errors.Internal("search of members failed", errors.WithCause(err))
		}

		systemMessage, err := t.sendTransferSystemMessage(ctx, uow, &transferMemberEventArgs{
			initiator: initiator,
			newMember: newMember,
			receivers: eventReceivers,
			threadID:  req.ThreadID,
			domainID:  newMember.DomainID,
		})
		if err != nil {
			return errors.Internal("failed to send system message", errors.WithCause(err))
		}

		systemMessages = append(systemMessages, systemMessage)

		if req.TargetIsBot {
			if err = t.adoptUntrackedBot(ctx, uow, req.ThreadID, newMember.ID); err != nil {
				return err
			}

			t.log().DebugContext(ctx, "transfer: target is bot, pushing bot control stack",
				"thread_id", req.ThreadID,
				"member_id", newMember.ID,
			)

			pushResult, pushErr := uow.BotControl().Push(ctx, model.BotControlTransition{
				ThreadID:    req.ThreadID,
				NewMemberID: newMember.ID,
				Reason:      model.BotControlReasonTransfer,
				TriggeredBy: &initiator.ID,
			})
			if pushErr != nil {
				t.log().ErrorContext(ctx, "transfer: failed to push bot control stack",
					"thread_id", req.ThreadID,
					"member_id", newMember.ID,
					"err", pushErr,
				)

				return errors.Internal("failed to push bot control", errors.WithCause(pushErr))
			}

			t.log().DebugContext(ctx, "transfer: bot control stack pushed",
				"thread_id", req.ThreadID,
				"member_id", newMember.ID,
			)

			prev := pushResult.Prev
			newPos := positionAfterPush(prev)

			if err = t.publishBotControlGranted(ctx, uow, newMember, prev, newPos, model.BotControlReasonTransfer, false); err != nil {
				return err
			}

			// If the initiator was also a bot, their stack entry is now orphaned
			// (dialog deleted, but stack row remains after Push). Pop it to keep
			// the stack consistent — Push already published Released/Granted for
			// the relevant members, so no additional events are needed here.
			if initiator.IsBot {
				if _, cleanupErr := uow.BotControl().Pop(ctx, req.ThreadID, initiator.ID, model.BotControlReasonTransfer, nil); cleanupErr != nil {
					t.log().WarnContext(ctx, "transfer: failed to clean up initiator bot stack entry after push",
						"thread_id", req.ThreadID,
						"member_id", initiator.ID,
						"err", cleanupErr,
					)
				}
			}
		} else if initiator.IsBot {
			// Initiator is a bot being transferred out to a non-bot agent.
			// Pop the initiator from the stack and publish bot control events,
			// mirroring the RemoveMember bot control flow.
			t.log().DebugContext(ctx, "transfer: initiator is bot, popping bot control stack",
				"thread_id", req.ThreadID,
				"member_id", initiator.ID,
			)

			// Handoff to a human agent RELEASES bot control entirely (bot_controller_id = NULL,
			// no owner-bot fallback, no granted event) so the owner bot is not re-woken while the
			// agent handles the thread. Pop returns nil for handoff, so the block below is skipped.
			newTop, popErr := uow.BotControl().Pop(ctx, req.ThreadID, initiator.ID, model.BotControlReasonHandoff, nil)
			if popErr != nil {
				t.log().ErrorContext(ctx, "transfer: failed to pop initiator bot control stack",
					"thread_id", req.ThreadID,
					"member_id", initiator.ID,
					"err", popErr,
				)

				return errors.Internal("failed to pop bot control", errors.WithCause(popErr))
			}

			if newTop != nil && newTop.MemberID != nil {
				newTopDialog := botControlStackEntryToDialog(newTop)
				if err = t.publishBotControlGranted(ctx, uow, newTopDialog, &model.BotControlStackEntry{
					MemberID:  &initiator.ID,
					Position:  newTop.Position + 1,
					ContactID: initiator.ContactID,
				}, newTop.Position, model.BotControlReasonTransfer, true); err != nil {
					return err
				}
			}
		}

		if !req.TargetIsBot && !initiator.IsBot && model.IsAgent(false, req.NewMemberRole) {
			if err = t.releaseControlToAgent(ctx, uow, req.ThreadID, newMember.DomainID); err != nil {
				return err
			}
		}

		// The new member joined first, so it holds the conversation.
		if err = closeAfterLeave(ctx, uow, req.ThreadID, newMember.DomainID, initiator.ID, initiator.IsBot); err != nil {
			return err
		}

		newMemberID = newMember.ID

		return nil
	})
	if err != nil {
		return uuid.Nil, err
	}

	t.dispatchSystemMessages(ctx, systemMessages)

	return newMemberID, nil
}

func (t *ThreadManagementService) verifyAddMember(ctx context.Context, initiator *model.ThreadDialogExtended, targetContactID uuid.UUID, role model.ThreadRole) error {
	if initiator == nil {
		return errors.NotFound("thread not found or initiator does not have permission", errors.WithCause(errNotThreadMemberError))
	}

	if initiator.ContactID == targetContactID {
		return errors.InvalidArgument("cannot add self as member")
	}

	err := t.verifyAddMemberInitiatorPermissions(initiator.ThreadRole, role, &initiator.Permissions)
	if err != nil {
		return err
	}

	err = t.verifyAddMemberTargetPrivacy(ctx, initiator.ContactID, targetContactID)
	if err != nil {
		return err
	}

	return nil
}

func (t *ThreadManagementService) verifyAddMemberInitiatorPermissions(initiatorRole, targetRole model.ThreadRole, initiatorPermissions *model.ThreadPermissions) error {
	if initiatorPermissions == nil {
		return errors.InvalidArgument("permissions cannot be nil")
	}

	if !initiatorPermissions.CanAddMembers {
		return errors.Forbidden("initiator does not have permission to invite members")
	}

	if initiatorRole < targetRole {
		return errors.Forbidden("initiator does not have permission to invite a member with higher role")
	}

	return nil
}

func (t *ThreadManagementService) verifyAddMemberTargetPrivacy(ctx context.Context, initiatorContactID, targetContactID uuid.UUID) error {
	err := t.privacyChecker.CanInvite(ctx, initiatorContactID, targetContactID)
	if err != nil {
		return err
	}

	return nil
}

type addMemberEventArgs struct {
	initiator *model.ThreadDialogExtended
	// initiatorContactID is the acting contact even when the initiator is not a
	// thread member (system path): used to record the system message sender.
	initiatorContactID uuid.UUID
	newMember          *model.ThreadDialogExtended
	receivers          []*model.ThreadDialog
	threadID           uuid.UUID
	domainID           int
}

type removeMemberEventArgs struct {
	initiator *model.ThreadDialogExtended
	// initiatorContactID: see addMemberEventArgs.initiatorContactID.
	initiatorContactID uuid.UUID
	member             *model.ThreadDialogExtended
	receivers          []*model.ThreadDialog
	reason             *string
	domainID           int
}

type transferMemberEventArgs struct {
	initiator *model.ThreadDialogExtended
	newMember *model.ThreadDialogExtended
	receivers []*model.ThreadDialog
	threadID  uuid.UUID
	domainID  int
}

func (t *ThreadManagementService) sendAddMemberSystemMessage(ctx context.Context, uow store.UnitOfWork, args *addMemberEventArgs) (*model.Message, error) {
	if args == nil {
		return nil, errors.New("add member event args cannot be nil")
	}

	if args.newMember == nil {
		return nil, errors.New("target member cannot be nil")
	}

	if args.receivers == nil {
		return nil, errors.New("message recipients cannot be nil")
	}

	if args.domainID <= 0 {
		return nil, errors.InvalidArgument("domain id must be greater than zero", errors.WithID("service.thread_manager.send_add_member_system_message"))
	}

	var (
		newMember     = args.newMember
		body          = "Member added"
		systemMessage = &model.MessageSystem{
			Type: memberAddedSystemMessageType,
			Metadata: map[string]any{
				"new_member_id":         newMember.ID,
				"new_member_contact_id": newMember.ContactID,
				"new_member_role":       newMember.ThreadRole,
				"thread_id":             args.threadID,
			},
		}
		message = &model.Message{
			IdempotencyKey: uuid.NewString(),
			ThreadID:       args.threadID,
			DomainID:       int32(args.domainID),
			To:             args.receivers,
			Type:           model.MessageTypeSystem,
			System:         systemMessage,
			Body:           body,
			Metadata:       model.BuildMetadata(body, nil),
			SendTo: shared.Peer{
				ID:   newMember.ContactID,
				Type: shared.PeerContact,
			},
		}
		initiator = args.initiator
	)
	if initiator != nil {
		message.SenderID = initiator.ContactID
		message.From = shared.Peer{
			ID:   initiator.ContactID,
			Type: shared.PeerContact,
		}
		message.Member = &model.ThreadDialog{
			BaseModel: shared.BaseModel{
				ID: initiator.ID,
			},
			ContactID:  initiator.ContactID,
			ThreadID:   initiator.ThreadID,
			ThreadRole: initiator.ThreadRole,
		}
	} else if args.initiatorContactID != uuid.Nil {
		// System path: the actor (schema/engine contact) is not a thread member,
		// so there is no Member to enrich, but we still record it as the sender.
		message.SenderID = args.initiatorContactID
		message.From = shared.Peer{
			ID:   args.initiatorContactID,
			Type: shared.PeerContact,
		}
	}

	savedMsg, err := t.sendThreadSystemMessage(ctx, uow, message)
	if err != nil {
		return nil, err
	}

	joinedEvent := &event.MemberJoined{
		MessageID:  savedMsg.ID,
		ThreadID:   args.threadID,
		DomainID:   int32(args.domainID),
		ContactID:  newMember.ContactID,
		OccurredAt: savedMsg.CreatedAt,
		System:     event.NewSystemPayload(systemMessage.Type, systemMessage.Metadata),
	}

	if err := t.publishMemberEvent(ctx, uow, joinedEvent); err != nil {
		return nil, err
	}

	return savedMsg, nil
}

func (t *ThreadManagementService) dispatchSystemMessages(ctx context.Context, messages []*model.Message) {
	if t.providers == nil {
		return
	}

	for _, msg := range messages {
		if msg == nil {
			continue
		}

		if err := t.providers.SendMessage(ctx, msg); err != nil {
			t.log().ErrorContext(ctx, "failed to deliver system message to external providers",
				"thread_id", msg.ThreadID,
				"message_id", msg.ID,
				"err", err,
			)
		}
	}
}

func (t *ThreadManagementService) sendThreadSystemMessage(ctx context.Context, uow store.UnitOfWork, msg *model.Message) (*model.Message, error) {
	if msg.ThreadID == uuid.Nil {
		return nil, errors.New("thread id cannot be nil")
	}

	if msg.DomainID <= 0 {
		return nil, errors.New("domain id must be greater than zero")
	}

	if msg.To == nil {
		return nil, errors.New("message recipients cannot be nil")
	}

	savedMsg, err := saveInConversation(ctx, uow, msg, uow.Messages().SaveSystemMessage, nil)
	if err != nil {
		return nil, err
	}

	savedMsg.To = msg.To
	savedMsg.From = msg.From

	if err = t.tagHooks.OnMessage(ctx, uow, savedMsg); err != nil {
		return nil, err
	}

	savedMsg.WithCreatedEvent(ctx, uuid.NewString())
	events := savedMsg.Events()

	for _, e := range events {
		if err = uow.Outbox().Publish(ctx, buildMessageCreatedTopic(e.RecipientID(), e.Version()), e); err != nil {
			return nil, err
		}
	}

	return savedMsg, nil
}

func (t *ThreadManagementService) RemoveMember(ctx context.Context, req *dto.RemoveMemberRequest) error {
	if req == nil {
		return errors.New("remove member request cannot be nil")
	}

	initiator, target, err := t.uow.ThreadDialogStore().FindActorsPair(ctx, req.InitiatorContactID, req.TargetMemberID)
	if err != nil {
		return err
	}

	if target == nil {
		return errors.NotFound("target not found")
	}

	var systemMessages []*model.Message

	// System calls skip permission checks but still carry an initiator contact
	// for sender attribution; regular user calls are always verified.
	if !req.SystemCall && req.InitiatorContactID != uuid.Nil {
		err = t.verifyRemoveMember(initiator, target)
		if err != nil {
			return err
		}
	}

	err = t.uow.WithinTransaction(ctx, func(ctx context.Context, uow store.UnitOfWork) error {
		// Lock order thread -> thread_dialog, same as Send.
		if err := uow.ThreadStore().LockForUpdate(ctx, target.ThreadID); err != nil {
			return err
		}

		eventReceivers, err := uow.ThreadDialogStore().GetQuickView(ctx, &model.ThreadDialogStoreFilter{
			ThreadIDs:      []uuid.UUID{target.ThreadID},
			IncludeDeleted: false,
		})
		if err != nil {
			return err
		}

		domainID := target.DomainID
		if domainID <= 0 && initiator != nil {
			domainID = initiator.DomainID
		}

		if target.IsBot {
			var triggeredBy *uuid.UUID
			if initiator != nil {
				triggeredBy = &initiator.ID
			}

			newTop, popErr := uow.BotControl().Pop(ctx, target.ThreadID, target.ID, model.BotControlReasonRemoved, triggeredBy)
			if popErr != nil {
				return errors.Internal("failed to pop bot control", errors.WithCause(popErr))
			}

			if newTop != nil && newTop.MemberID != nil {
				newTopDialog := botControlStackEntryToDialog(newTop)
				if err = t.publishBotControlGranted(ctx, uow, newTopDialog, &model.BotControlStackEntry{
					MemberID: &target.ID,
					Position: newTop.Position + 1,
				}, newTop.Position, model.BotControlReasonRemoved, true); err != nil {
					return err
				}
			}

			// Pop already soft-deletes auto_leave dialogs; only delete permanent ones manually
			if !target.AutoLeave {
				if err = uow.ThreadDialogStore().Delete(ctx, target.ID, req.Reason); err != nil {
					return err
				}
			}
		} else {
			if err = uow.ThreadDialogStore().Delete(ctx, target.ID, req.Reason); err != nil {
				return err
			}

			if err = t.tagHooks.OnMemberLeft(ctx, uow, target.ThreadID, target.ContactID); err != nil {
				return err
			}

			if model.IsAgent(target.IsBot, target.ThreadRole) {
				if err = t.restoreControlAfterAgent(ctx, uow, target.ThreadID, domainID); err != nil {
					return err
				}
			}
		}

		systemMessage, err := t.sendRemoveMemberSystemMessage(ctx, uow, &removeMemberEventArgs{
			initiator:          initiator,
			initiatorContactID: req.InitiatorContactID,
			member:             target,
			receivers:          eventReceivers,
			reason:             req.Reason,
			domainID:           domainID,
		})
		if err != nil {
			return err
		}

		systemMessages = append(systemMessages, systemMessage)

		// After the leave message is stored in the conversation it may close.
		return closeAfterLeave(ctx, uow, target.ThreadID, domainID, target.ID, target.IsBot)
	})
	if err != nil {
		return err
	}

	t.dispatchSystemMessages(ctx, systemMessages)

	return nil
}

func (t *ThreadManagementService) sendRemoveMemberSystemMessage(ctx context.Context, uow store.UnitOfWork, args *removeMemberEventArgs) (*model.Message, error) {
	if args == nil {
		return nil, errors.New("remove member event args cannot be nil")
	}

	if args.member == nil {
		return nil, errors.New("removed member cannot be nil")
	}

	if args.receivers == nil {
		return nil, errors.New("message recipients cannot be nil")
	}

	if args.domainID <= 0 {
		return nil, errors.InvalidArgument("domain id must be greater than zero", errors.WithID("service.thread_manager.send_remove_member_system_message"))
	}

	removedMember := args.member

	metadata := map[string]any{
		"removed_member_id":         removedMember.ID,
		"removed_member_contact_id": removedMember.ContactID,
		"thread_id":                 removedMember.ThreadID,
	}
	if args.reason != nil {
		metadata["reason"] = *args.reason
	}

	body := "Member removed"

	message := &model.Message{
		IdempotencyKey: uuid.NewString(),
		ThreadID:       removedMember.ThreadID,
		DomainID:       int32(args.domainID),
		To:             args.receivers,
		Type:           model.MessageTypeSystem,
		Body:           body,
		Metadata:       model.BuildMetadata(body, nil),
		System: &model.MessageSystem{
			Type:     memberRemovedSystemMessageType,
			Metadata: metadata,
		},
		SendTo: shared.Peer{
			ID:   removedMember.ContactID,
			Type: shared.PeerContact,
		},
	}
	if args.initiator != nil {
		message.SenderID = args.initiator.ContactID
		message.From = shared.Peer{
			ID:   args.initiator.ContactID,
			Type: shared.PeerContact,
		}
		message.Member = &model.ThreadDialog{
			BaseModel: shared.BaseModel{
				ID: args.initiator.ID,
			},
			ContactID:  args.initiator.ContactID,
			ThreadID:   args.initiator.ThreadID,
			ThreadRole: args.initiator.ThreadRole,
		}
	} else if args.initiatorContactID != uuid.Nil {
		// System path: actor is not a thread member; record it as sender only.
		message.SenderID = args.initiatorContactID
		message.From = shared.Peer{
			ID:   args.initiatorContactID,
			Type: shared.PeerContact,
		}
	}

	savedMsg, err := t.sendThreadSystemMessage(ctx, uow, message)
	if err != nil {
		return nil, err
	}

	leftEvent := &event.MemberLeft{
		MessageID:  savedMsg.ID,
		ThreadID:   removedMember.ThreadID,
		DomainID:   int32(args.domainID),
		ContactID:  removedMember.ContactID,
		OccurredAt: savedMsg.CreatedAt,
		System:     event.NewSystemPayload(memberRemovedSystemMessageType, metadata),
	}

	if err := t.publishMemberEvent(ctx, uow, leftEvent); err != nil {
		return nil, err
	}

	return savedMsg, nil
}

func (t *ThreadManagementService) sendTransferSystemMessage(ctx context.Context, uow store.UnitOfWork, args *transferMemberEventArgs) (*model.Message, error) {
	if args == nil {
		return nil, errors.New("transfer member event args cannot be nil")
	}

	if args.initiator == nil {
		return nil, errors.New("initiator member cannot be nil")
	}

	if args.newMember == nil {
		return nil, errors.New("new member cannot be nil")
	}

	if args.receivers == nil {
		return nil, errors.New("message recipients cannot be nil")
	}

	if args.domainID <= 0 {
		return nil, errors.InvalidArgument("domain id must be greater than zero", errors.WithID("service.thread_manager.send_transfer_system_message"))
	}

	metadata := map[string]any{
		"new_member_id":                 args.newMember.ID,
		"new_member_contact_id":         args.newMember.ContactID,
		"new_member_role":               args.newMember.ThreadRole,
		"transferred_member_id":         args.initiator.ID,
		"transferred_member_contact_id": args.initiator.ContactID,
		"thread_id":                     args.threadID,
	}

	message := &model.Message{
		IdempotencyKey: uuid.NewString(),
		ThreadID:       args.threadID,
		DomainID:       int32(args.domainID),
		To:             args.receivers,
		Type:           model.MessageTypeSystem,
		System: &model.MessageSystem{
			Type:     memberTransferedSystemMessageType,
			Metadata: metadata,
		},
		Metadata: model.BuildMetadata("", nil),
		From: shared.Peer{
			ID:   args.initiator.ContactID,
			Type: shared.PeerContact,
		},
		SendTo: shared.Peer{
			ID:   args.newMember.ContactID,
			Type: shared.PeerContact,
		},
		Member: &model.ThreadDialog{
			BaseModel:  shared.BaseModel{ID: args.initiator.ID},
			ContactID:  args.initiator.ContactID,
			ThreadID:   args.initiator.ThreadID,
			ThreadRole: args.initiator.ThreadRole,
		},
	}

	savedMsg, err := t.sendThreadSystemMessage(ctx, uow, message)
	if err != nil {
		return nil, err
	}

	leftEvent := &event.MemberLeft{
		MessageID:  savedMsg.ID,
		ThreadID:   args.threadID,
		DomainID:   int32(args.domainID),
		ContactID:  args.initiator.ContactID,
		OccurredAt: savedMsg.CreatedAt,
		System:     event.NewSystemPayload(memberTransferedSystemMessageType, metadata),
	}
	if err = t.publishMemberEvent(ctx, uow, leftEvent); err != nil {
		return nil, err
	}

	joinedEvent := &event.MemberJoined{
		MessageID:  savedMsg.ID,
		ThreadID:   args.threadID,
		DomainID:   int32(args.domainID),
		ContactID:  args.newMember.ContactID,
		OccurredAt: savedMsg.CreatedAt,
		System:     event.NewSystemPayload(memberTransferedSystemMessageType, metadata),
	}

	if err := t.publishMemberEvent(ctx, uow, joinedEvent); err != nil {
		return nil, err
	}

	return savedMsg, nil
}

func (t *ThreadManagementService) verifyRemoveMember(initiator, target *model.ThreadDialogExtended) error {
	if initiator == nil {
		return errors.NotFound("thread not found or initiator does not have permission", errors.WithCause(errNotThreadMemberError))
	}

	if target == nil {
		return errors.NotFound("target not found")
	}

	if initiator.ID == target.ID {
		return nil
	}

	err := t.verifyRemoveMemberInitiatorPermissions(initiator.ThreadRole, target.ThreadRole, &initiator.Permissions, target.IsBot)
	if err != nil {
		return err
	}

	return nil
}

func (t *ThreadManagementService) verifyRemoveMemberInitiatorPermissions(initiatorRole, targetRole model.ThreadRole, initiatorPermissions *model.ThreadPermissions, targetIsBot bool) error {
	if initiatorPermissions == nil {
		return errors.InvalidArgument("permissions cannot be nil", errors.WithID("service.thread_manager.verify_remove_member_initiator_permissions"))
	}

	if !initiatorPermissions.CanRemoveMembers {
		return errors.Forbidden("initiator does not have permission to remove members", errors.WithID("service.thread_manager.verify_remove_member_initiator_permissions"))
	}

	// Releasing a bot is not a peer takeover: in a bot-control thread both the
	// operator and the bot are RoleOwner, so the strict "must outrank" rule would
	// block an owner from ever reclaiming the chat. Allow an equal-or-higher role
	// to release a bot; human-to-human removal keeps the strict hierarchy.
	if targetIsBot {
		if initiatorRole < targetRole {
			return errors.Forbidden("initiator does not have permission to remove members", errors.WithID("service.thread_manager.verify_remove_member_initiator_permissions"))
		}

		return nil
	}

	if initiatorRole <= targetRole {
		return errors.Forbidden("initiator does not have permission to remove members", errors.WithID("service.thread_manager.verify_remove_member_initiator_permissions"))
	}

	return nil
}

// CompleteBotControl is called by flow_manager when a bot schema finishes execution.
// It pops the bot from the control stack and returns control to the previous controller.
// Unlike RemoveMember, this is a voluntary release — reason logged as "completed".
func (t *ThreadManagementService) CompleteBotControl(ctx context.Context, req *dto.CompleteBotControlRequest) error {
	if req == nil {
		return errors.InvalidArgument("request cannot be nil", errors.WithID("service.thread_manager.complete_bot_control"))
	}

	if req.ThreadID == uuid.Nil {
		return errors.InvalidArgument("thread_id is required", errors.WithID("service.thread_manager.complete_bot_control"))
	}

	if req.MemberID == uuid.Nil {
		return errors.InvalidArgument("member_id is required", errors.WithID("service.thread_manager.complete_bot_control"))
	}

	return t.uow.WithinTransaction(ctx, func(ctx context.Context, uow store.UnitOfWork) error {
		// Lock order thread -> thread_dialog, same as Send.
		if err := uow.ThreadStore().LockForUpdate(ctx, req.ThreadID); err != nil {
			if errors.Code(err) == codes.NotFound {
				// Late call for a thread that is gone — nothing to complete.
				return nil
			}

			return err
		}

		thread, err := uow.ThreadStore().Get(ctx, queryobject.NewThreadQueryObject().WithIDFilter(req.ThreadID).WithDomainIDFilter(req.DomainID))
		if err != nil {
			if errors.Code(err) == codes.NotFound {
				// No such thread in the caller's domain — nothing to complete there.
				return nil
			}

			return err
		}

		if thread.OwnerBotID != nil && *thread.OwnerBotID == req.MemberID {
			// The owner bot stays on the stack and in control, so the next customer message
			// restarts its schema; its end only ends the conversation.
			t.log().DebugContext(ctx, "owner bot completed: owner kept as controller",
				"thread_id", req.ThreadID, "owner_bot_id", req.MemberID)

			return endOwnerFlow(ctx, uow, thread, req.ConversationID, req.CloseReason())
		}

		stack, err := uow.BotControl().GetStack(ctx, req.ThreadID)
		if err != nil {
			return err
		}

		// CompleteBotControl is order-independent and idempotent. By the time a bot's schema
		// ends, control may already have moved on: a joinQueue transfer adds the next bot and
		// pushes it on top before this call arrives. So we remove the caller from wherever it
		// sits on the stack and hand control onward only if it was the active controller.
		if len(stack) == 0 {
			// Late or duplicate call after the stack already cleared — nothing to complete.
			return nil
		}

		var completing *model.BotControlStackEntry

		for _, entry := range stack {
			if entry.MemberID != nil && *entry.MemberID == req.MemberID {
				completing = entry

				break
			}
		}

		if completing == nil {
			// Caller already left the stack (duplicate call, or removed via another path).
			return nil
		}

		top := stack[len(stack)-1]
		wasActiveController := top.MemberID != nil && *top.MemberID == req.MemberID
		completedPosition := completing.Position

		newTop, err := uow.BotControl().Pop(ctx, req.ThreadID, req.MemberID, model.BotControlReasonCompleted, nil)
		if err != nil {
			return err
		}

		// The bot was the last to hold a conversation whose owner flow had ended.
		if err = closeIfFlowEnded(ctx, uow, req.ThreadID, thread.DomainID); err != nil {
			return err
		}

		// A transient bot below the top completed (an intermediate hop in a chain of transfers).
		// Pop soft-deleted its auto_leave dialog, but the active controller is unchanged, so no
		// grant must be published — publishing one would re-grant control to the running top bot.
		if !wasActiveController {
			t.log().DebugContext(ctx, "non-active bot completed, removed from stack without regranting control",
				"thread_id", req.ThreadID, "member_id", req.MemberID, "completed_position", completedPosition)

			return nil
		}

		if newTop == nil || newTop.MemberID == nil {
			return nil
		}

		// Control fell back to the owner bot after a transient (auto_leave) bot completed. Do
		// NOT publish a granted event here: that grant is what makes flow_manager start the
		// owner schema the instant the transient leaves, instead of on the next customer
		// message — the regression being fixed. Pop already re-pointed bot_controller_id at the
		// owner, so we KEEP it set (do not clear): the next inbound message is routed to the
		// owner and flow_manager starts its schema from scratch via nodeMessage. This is the
		// crucial difference from the reverted owner-idle attempt, which cleared the controller
		// to NULL and relied on ensureBotControl to re-grant — so the schema never woke.
		// A non-owner bot still below on the stack (nested transient) is resumed via the grant.
		if thread.OwnerBotID != nil && *newTop.MemberID == *thread.OwnerBotID {
			t.log().InfoContext(ctx, "transient bot completed, owner kept as controller to start on next message",
				"thread_id", req.ThreadID, "owner_bot_id", *newTop.MemberID)

			// flow_manager resumes the owner schema the transient paused; its end closes it.
			return nil
		}

		return t.publishBotControlGranted(ctx, uow, botControlStackEntryToDialog(newTop), &model.BotControlStackEntry{
			MemberID:  &req.MemberID,
			Position:  completedPosition,
			ContactID: top.ContactID,
		}, newTop.Position, model.BotControlReasonCompleted, true)
	})
}

func (t *ThreadManagementService) ReleaseBotControl(ctx context.Context, uow store.UnitOfWork, req *dto.ReleaseBotControlRequest) error {
	if req == nil {
		return errors.InvalidArgument("request cannot be nil", errors.WithID("service.thread_manager.release_bot_control"))
	}

	if req.ThreadID == uuid.Nil {
		return errors.InvalidArgument("thread_id is required", errors.WithID("service.thread_manager.release_bot_control"))
	}

	stack, err := uow.BotControl().GetStack(ctx, req.ThreadID)
	if err != nil {
		return err
	}

	var triggeredBy *uuid.UUID
	if req.InitiatorMemberID != uuid.Nil {
		triggeredBy = &req.InitiatorMemberID
	}

	if req.All {
		released, err := t.releaseWholeStack(ctx, uow, req, stack, triggeredBy)
		if err != nil || released {
			return err
		}
	}

	if len(stack) == 0 || stack[len(stack)-1].MemberID == nil {
		releasedMemberID, err := uow.BotControl().ClearController(ctx, req.ThreadID)
		if err != nil {
			return err
		}

		if releasedMemberID == nil {
			if req.All {
				return t.releaseOwnerBotOffStack(ctx, uow, req)
			}

			return nil
		}

		return t.publishBotControlReleased(ctx, uow, req.ThreadID, *releasedMemberID, uuid.Nil, 0, req.DomainID, nil, model.BotControlReasonClientLeave)
	}

	active := stack[len(stack)-1]
	activeMemberID := *active.MemberID
	activePosition := active.Position

	newTop, err := uow.BotControl().Pop(ctx, req.ThreadID, activeMemberID, model.BotControlReasonClientLeave, triggeredBy)
	if err != nil {
		return err
	}

	var nextMemberID *uuid.UUID
	if newTop != nil {
		nextMemberID = newTop.MemberID
	}

	if err = t.publishBotControlReleased(ctx, uow, req.ThreadID, activeMemberID, active.ContactID, activePosition, req.DomainID, nextMemberID, model.BotControlReasonClientLeave); err != nil {
		return err
	}

	if newTop == nil || newTop.MemberID == nil {
		return nil
	}

	return t.publishBotControlGranted(ctx, uow, botControlStackEntryToDialog(newTop), &model.BotControlStackEntry{
		MemberID: &activeMemberID,
		Position: activePosition,
	}, newTop.Position, model.BotControlReasonClientLeave, true)
}

// releaseWholeStack pops every bot, top first, and grants control to none, so no schema
// starts until the customer writes again; false when the stack was empty.
func (t *ThreadManagementService) releaseWholeStack(ctx context.Context, uow store.UnitOfWork, req *dto.ReleaseBotControlRequest, stack []*model.BotControlStackEntry, triggeredBy *uuid.UUID) (bool, error) {
	var released bool

	for i := len(stack) - 1; i >= 0; i-- {
		entry := stack[i]
		if entry.MemberID == nil {
			continue
		}

		if _, err := uow.BotControl().Pop(ctx, req.ThreadID, *entry.MemberID, model.BotControlReasonClientLeave, triggeredBy); err != nil {
			return false, err
		}

		if err := t.publishBotControlReleased(ctx, uow, req.ThreadID, *entry.MemberID, entry.ContactID, entry.Position, req.DomainID, nil, model.BotControlReasonClientLeave); err != nil {
			return false, err
		}

		released = true
	}

	return released, nil
}

// releaseOwnerBotOffStack announces the owner bot's release when no bot is on the stack
// or in control: its schema may still wait under an agent.
func (t *ThreadManagementService) releaseOwnerBotOffStack(ctx context.Context, uow store.UnitOfWork, req *dto.ReleaseBotControlRequest) error {
	thread, err := uow.ThreadStore().Get(ctx, queryobject.NewThreadQueryObject().WithIDFilter(req.ThreadID).WithDomainIDFilter(req.DomainID))
	if err != nil {
		return err
	}

	if thread.OwnerBotID == nil {
		return nil
	}

	var contactID uuid.UUID
	if ownerBot := memberByID(thread.Members, *thread.OwnerBotID); ownerBot != nil {
		contactID = ownerBot.ContactID
	}

	return t.publishBotControlReleased(ctx, uow, req.ThreadID, *thread.OwnerBotID, contactID, 0, req.DomainID, nil, model.BotControlReasonClientLeave)
}

// RemoveAgents does not restore bot control: the initiator ends the conversation.
func (t *ThreadManagementService) RemoveAgents(ctx context.Context, uow store.UnitOfWork, req *dto.RemoveAgentsRequest) ([]*model.Message, error) {
	members, err := uow.ThreadDialogStore().GetQuickView(ctx, &model.ThreadDialogStoreFilter{
		ThreadIDs: []uuid.UUID{req.ThreadID},
	})
	if err != nil {
		return nil, err
	}

	var (
		initiator *model.ThreadDialogExtended
		left      []*model.Message
		// receivers include the leaving agent, as in RemoveMember.
		receivers = members
	)

	for _, m := range members {
		if m != nil && m.ContactID == req.InitiatorContactID {
			initiator = &model.ThreadDialogExtended{BaseModel: m.BaseModel, ContactID: m.ContactID, ThreadID: req.ThreadID, ThreadRole: m.ThreadRole}
		}
	}

	for _, m := range members {
		if m == nil || !model.IsAgent(m.IsBot, m.ThreadRole) {
			continue
		}

		if err = uow.ThreadDialogStore().Delete(ctx, m.ID, &req.Reason); err != nil {
			return nil, err
		}

		if err = t.tagHooks.OnMemberLeft(ctx, uow, req.ThreadID, m.ContactID); err != nil {
			return nil, err
		}

		msg, err := t.sendRemoveMemberSystemMessage(ctx, uow, &removeMemberEventArgs{
			initiator:          initiator,
			initiatorContactID: req.InitiatorContactID,
			member:             &model.ThreadDialogExtended{BaseModel: m.BaseModel, ContactID: m.ContactID, ThreadID: req.ThreadID},
			receivers:          receivers,
			reason:             &req.Reason,
			domainID:           req.DomainID,
		})
		if err != nil {
			return nil, err
		}

		left = append(left, msg)

		// A copy: the saved message keeps the slice it was addressed to.
		receivers = slices.DeleteFunc(slices.Clone(receivers), func(r *model.ThreadDialog) bool { return r == m })
	}

	return left, nil
}

// HandBackToBot gives the conversation to the thread's bot; the operator stays in the thread.
func (t *ThreadManagementService) HandBackToBot(ctx context.Context, req *dto.HandBackToBotRequest) error {
	if req == nil {
		return errors.InvalidArgument("request cannot be nil", errors.WithID("service.thread_manager.hand_back_to_bot"))
	}

	if err := t.verifyOperator(ctx, req.ThreadID, req.InitiatorContactID, "service.thread_manager.hand_back_to_bot"); err != nil {
		return err
	}

	return t.uow.WithinTransaction(ctx, func(ctx context.Context, uow store.UnitOfWork) error {
		// Lock order thread -> thread_dialog, same as Send.
		if err := uow.ThreadStore().LockForUpdate(ctx, req.ThreadID); err != nil {
			return err
		}

		controller, _, err := uow.BotControl().RestoreController(ctx, req.ThreadID)
		if err != nil {
			return err
		}

		if controller == nil {
			return errors.New("thread has no bot to hand the conversation back to",
				errors.WithCode(codes.FailedPrecondition), errors.WithID("service.thread_manager.hand_back_to_bot"))
		}

		// With the owner bot in control its flow's end closes the conversation, not an agent leaving.
		if err = resumeOwnerFlow(ctx, uow, req.ThreadID, req.DomainID); err != nil {
			return err
		}

		dialog := botControlStackEntryToDialog(controller)
		if dialog.DomainID <= 0 {
			dialog.DomainID = req.DomainID
		}

		return t.publishBotControlGranted(ctx, uow, dialog, nil, controller.Position, model.BotControlReasonAgentHandback, true)
	})
}

// TakeOverFromBot gives the conversation back to the calling operator.
func (t *ThreadManagementService) TakeOverFromBot(ctx context.Context, req *dto.TakeOverFromBotRequest) error {
	if req == nil {
		return errors.InvalidArgument("request cannot be nil", errors.WithID("service.thread_manager.take_over_from_bot"))
	}

	if err := t.verifyOperator(ctx, req.ThreadID, req.InitiatorContactID, "service.thread_manager.take_over_from_bot"); err != nil {
		return err
	}

	return t.uow.WithinTransaction(ctx, func(ctx context.Context, uow store.UnitOfWork) error {
		return t.releaseControlToAgent(ctx, uow, req.ThreadID, req.DomainID)
	})
}

// SetCRMContact stores the CRM contact an operator chose for the thread,
// notifies the members so their clients refresh the thread and, when asked,
// links the thread's IM contact to that CRM contact.
func (t *ThreadManagementService) SetCRMContact(ctx context.Context, req *dto.SetCRMContactRequest) error {
	const errID = "service.thread_manager.set_crm_contact"

	if req == nil {
		return errors.InvalidArgument("request cannot be nil", errors.WithID(errID))
	}

	source := req.Source
	if source == model.CRMContactSourceUnspecified {
		source = model.CRMContactSourceSelected
	}

	if !source.IsManual() {
		return errors.InvalidArgument("source must be selected, created or searched", errors.WithID(errID))
	}

	if err := t.verifyOperator(ctx, req.ThreadID, req.InitiatorContactID, errID); err != nil {
		return err
	}

	err := t.uow.WithinTransaction(ctx, func(ctx context.Context, uow store.UnitOfWork) error {
		if err := uow.ThreadStore().SetCRMContact(ctx, req.ThreadID, req.CRMContactID, source); err != nil {
			return err
		}

		participants, err := t.threadParticipants(ctx, uow, req.ThreadID)
		if err != nil {
			return err
		}

		updated := &event.ThreadUpdated{
			ThreadID:     req.ThreadID,
			DomainID:     int32(req.DomainID),
			UpdatedBy:    req.InitiatorContactID,
			CRMContactID: req.CRMContactID,
			OccurredAt:   time.Now().UTC(),
			Participants: participants,
		}

		return uow.Outbox().Publish(ctx, updated.Topic(), updated)
	})
	if err != nil {
		return err
	}

	// After commit: the operator's choice stands even if the CRM link fails.
	if req.LinkIMContact && req.CRMContactID != "" && t.contactIDs != nil {
		t.contactIDs.LinkChosenContact(ctx, req.ThreadID, req.DomainID, req.CRMContactID)
	}

	return nil
}

func (t *ThreadManagementService) releaseControlToAgent(ctx context.Context, uow store.UnitOfWork, threadID uuid.UUID, domainID int) error {
	releasedID, err := uow.BotControl().ClearController(ctx, threadID)
	if err != nil {
		return err
	}

	if releasedID == nil {
		return nil
	}

	members, err := uow.ThreadDialogStore().GetQuickView(ctx, &model.ThreadDialogStoreFilter{
		ThreadIDs: []uuid.UUID{threadID},
	})
	if err != nil {
		return errors.Internal("search of members failed", errors.WithCause(err))
	}

	var contactID uuid.UUID

	for _, m := range members {
		if m != nil && m.ID == *releasedID {
			contactID = m.ContactID

			break
		}
	}

	return t.publishBotControlReleased(ctx, uow, threadID, *releasedID, contactID, 0, domainID, nil, model.BotControlReasonAgentTakeover)
}

func (t *ThreadManagementService) restoreControlAfterAgent(ctx context.Context, uow store.UnitOfWork, threadID uuid.UUID, domainID int) error {
	members, err := uow.ThreadDialogStore().GetQuickView(ctx, &model.ThreadDialogStoreFilter{
		ThreadIDs: []uuid.UUID{threadID},
	})
	if err != nil {
		return errors.Internal("search of members failed", errors.WithCause(err))
	}

	if hasAgent(members) {
		return nil
	}

	controller, granted, err := uow.BotControl().RestoreController(ctx, threadID)
	if err != nil {
		return err
	}

	if controller == nil || !granted {
		return nil
	}

	dialog := botControlStackEntryToDialog(controller)
	if dialog.DomainID <= 0 {
		dialog.DomainID = domainID
	}

	return t.publishBotControlGranted(ctx, uow, dialog, nil, controller.Position, model.BotControlReasonAgentLeft, true)
}

func (t *ThreadManagementService) verifyOperator(ctx context.Context, threadID, contactID uuid.UUID, errID string) error {
	if threadID == uuid.Nil || contactID == uuid.Nil {
		return errors.InvalidArgument("thread_id and initiator are required", errors.WithID(errID))
	}

	initiator, _, err := t.findAddMemberActors(ctx, threadID, contactID, uuid.Nil)
	if err != nil {
		return err
	}

	if initiator == nil || !model.IsAgent(initiator.IsBot, initiator.ThreadRole) {
		return errors.Forbidden("only an operator of the thread can switch it between the bot and the operator", errors.WithID(errID))
	}

	return nil
}

func hasAgent(members []*model.ThreadDialog) bool {
	for _, m := range members {
		if m != nil && model.IsAgent(m.IsBot, m.ThreadRole) {
			return true
		}
	}

	return false
}

func (t *ThreadManagementService) EnsureDirectThread(ctx context.Context, req *dto.EnsureDirectThreadRequest) (*model.Thread, error) {
	if req == nil {
		return nil, errors.InvalidArgument("request cannot be nil", errors.WithID("service.thread_manager.ensure_direct_thread"))
	}

	log := t.log().With("operation", "ensure_direct_thread")

	searchThreadQuery := model.ResolveThreadQuery{From: *req.From, To: *req.To, SendAs: req.SendAs}

	thread, err := t.searchThread(ctx, searchThreadQuery)
	if err != nil {
		log.ErrorContext(ctx, "searching thread", "err", err)

		return nil, err
	}

	if thread != nil {
		if thread.BotControllerID == nil && isBotMember(thread.Members, req.To.ID) {
			if err = t.ensureBotControl(ctx, thread, req.DomainID); err != nil {
				log.WarnContext(ctx, "failed to retroactively init bot control for existing thread", "thread_id", thread.ID, "err", err)
			}
		}

		t.refreshSource(ctx, sourceRefFromPeers(req.DomainID, req.From, req.To))

		return thread, nil
	}

	if thread, err = t.orchestrateDirectThreadCreation(ctx, req); err != nil {
		log.ErrorContext(ctx, "creating thread", "err", err)

		return nil, err
	}

	return thread, nil
}

func isBotMember(members []*model.ThreadDialog, contactID uuid.UUID) bool {
	for _, m := range members {
		if m != nil && m.ContactID == contactID {
			return m.IsBot
		}
	}

	return false
}

// adoptUntrackedBot runs before a bot is pushed onto the bot control stack. A thread can
// hold a bot member stored as a regular one (thread_dialog.is_bot=false, e.g. threads
// written straight to the database), which bot control never sees: the pushed bot would
// become the permanent owner while that bot keeps receiving customer messages. When the
// stack is empty, such a member (a bot by its contact) is marked as a bot and pushed
// first, so the incoming bot suspends it and hands control back to it on completion.
func (t *ThreadManagementService) adoptUntrackedBot(ctx context.Context, uow store.UnitOfWork, threadID, newMemberID uuid.UUID) error {
	adoptedID, err := uow.ThreadDialogStore().AdoptUntrackedBot(ctx, threadID, newMemberID)
	if err != nil {
		return err
	}

	if adoptedID == uuid.Nil {
		return nil
	}

	if _, err = uow.BotControl().Push(ctx, model.BotControlTransition{
		ThreadID:    threadID,
		NewMemberID: adoptedID,
		Reason:      model.BotControlReasonInitial,
	}); err != nil {
		return errors.Internal("failed to push adopted bot", errors.WithCause(err))
	}

	t.log().InfoContext(ctx, "adopted untracked bot member as thread owner before push",
		"thread_id", threadID,
		"member_id", adoptedID,
		"incoming_member_id", newMemberID,
	)

	return nil
}

// ensureBotControl initializes bot control for an existing thread that has none.
// Called when a thread was created without bot control but the To peer is a bot.
func (t *ThreadManagementService) ensureBotControl(ctx context.Context, thread *model.Thread, domainID int) error {
	// The owner bot takes control back, not another bot still in the thread.
	var botDialog *model.ThreadDialog
	if thread.OwnerBotID != nil {
		botDialog = memberByID(thread.Members, *thread.OwnerBotID)
	}

	for _, m := range thread.Members {
		if botDialog != nil {
			break
		}

		if m != nil && m.IsBot {
			botDialog = m
		}
	}

	if botDialog == nil || hasAgent(thread.Members) {
		return nil
	}

	return t.uow.WithinTransaction(ctx, func(ctx context.Context, uow store.UnitOfWork) error {
		stack, err := uow.BotControl().GetStack(ctx, thread.ID)
		if err != nil {
			return err
		}

		if len(stack) > 0 {
			// A stack already exists — this is the owner bot that never leaves the stack but
			// whose flow went idle (bot_controller_id was cleared on completion). Re-point the
			// controller at the existing top member instead of pushing a duplicate entry, so
			// the granted event below restarts its schema from scratch.
			top := stack[len(stack)-1]
			if top.MemberID != nil {
				if err = uow.BotControl().SetController(ctx, thread.ID, *top.MemberID); err != nil {
					return err
				}

				// Reflect the re-granted controller on the in-memory thread the caller returns:
				// the message being created off this thread must carry the correct
				// bot_controller_member_id, not the stale NULL left after completion.
				thread.BotControllerID = top.MemberID
			}
		} else {
			if _, err = uow.BotControl().Push(ctx, model.BotControlTransition{
				ThreadID:    thread.ID,
				NewMemberID: botDialog.ID,
				Reason:      model.BotControlReasonInitial,
			}); err != nil {
				return err
			}

			thread.BotControllerID = &botDialog.ID
		}

		dialog := &model.ThreadDialogExtended{}
		dialog.ID = botDialog.ID
		dialog.DomainID = domainID
		dialog.ThreadID = thread.ID
		dialog.ContactID = botDialog.ContactID
		dialog.AutoLeave = botDialog.AutoLeave
		dialog.IsBot = true

		return t.publishBotControlGranted(ctx, uow, dialog, nil, 0, model.BotControlReasonInitial, false)
	})
}

func (t *ThreadManagementService) searchThread(ctx context.Context, searchQuery model.ResolveThreadQuery) (*model.Thread, error) {
	thread, err := t.uow.ThreadStore().ResolveThread(ctx, searchQuery)
	if err != nil {
		return nil, err
	}

	return thread, nil
}

func (t *ThreadManagementService) orchestrateDirectThreadCreation(ctx context.Context, req *dto.EnsureDirectThreadRequest) (*model.Thread, error) {
	if req == nil {
		return nil, errors.New("request cannot be nil")
	}

	err := t.privacyChecker.CanSend(ctx, req.From.ID, req.To.ID)
	if err != nil {
		return nil, err
	}

	toIsBot := t.peerIsBot(ctx, req.To.ID, req.DomainID)

	t.refreshSource(ctx, sourceRefFromPeers(req.DomainID, req.From, req.To))

	var createdThread *model.Thread

	err = t.uow.WithinTransaction(ctx, func(ctx context.Context, uow store.UnitOfWork) error {
		savedThread, err := t.createDirectThread(ctx, uow, req.DomainID, req.From, req.To)
		if err != nil {
			return err
		}

		createdThread = savedThread

		members, err := t.initializeDirectThreadDialogs(ctx, uow, createdThread.ID, req.DomainID, req.From, req.To, toIsBot)
		if err != nil {
			return err
		}

		for _, member := range members {
			createdThread.Members = append(createdThread.Members, extendedThreadDialogToSimpleMapper(member))
		}

		// Bot control was just pushed for the target bot (see initializeDirectThreadDialogs).
		// Reflect it on the in-memory thread so the first message created off this thread
		// carries bot_controller_member_id — otherwise strict delivery would drop that first
		// inbound message and the bot would only start from the synthesized grant, losing it.
		if toIsBot {
			for _, member := range members {
				if member == nil || !member.IsBot {
					continue
				}

				id := member.ID
				createdThread.BotControllerID = &id

				break
			}
		}

		events, err := t.buildDirectThreadCreatedEvents(createdThread, req.From, req.To)
		if err != nil {
			return err
		}

		if err = t.publishThreadCreatedEvents(ctx, uow, events...); err != nil {
			return err
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	// After commit, in the background: find the client's CRM contact.
	if t.contactIDs != nil {
		t.contactIDs.IdentifyNewThread(ctx, createdThread.ID, req.DomainID)
	}

	return createdThread, nil
}

func (t *ThreadManagementService) peerIsBot(ctx context.Context, contactID uuid.UUID, domainID int) bool {
	if t.contactInfo == nil {
		t.log().WarnContext(ctx, "contactInfo is nil, assuming peer is not a bot", "contact_id", contactID)

		return false
	}

	isBot, err := t.contactInfo.IsBot(ctx, contactID, domainID)
	if err != nil {
		t.log().WarnContext(ctx, "failed to resolve is_bot for peer, assuming false", "contact_id", contactID, "err", err)

		return false
	}

	t.log().DebugContext(ctx, "resolved peer is_bot", "contact_id", contactID, "domain_id", domainID, "is_bot", isBot)

	return isBot
}

func (t *ThreadManagementService) createDirectThread(ctx context.Context, uow store.UnitOfWork, domainID int, from, to *shared.Peer) (*model.Thread, error) {
	if from == nil || to == nil {
		return nil, errors.New("from and to peers cannot be nil")
	}

	if uow == nil {
		return nil, errors.New("unit of work cannot be nil")
	}

	var (
		now          = time.Now().UTC()
		directThread = &model.Thread{
			DomainID:  domainID,
			CreatedAt: now,
			UpdatedAt: now,
			Kind:      model.ThreadDirect,
		}
	)

	createdThread, err := uow.ThreadStore().Create(ctx, directThread)
	if err != nil {
		return nil, err
	}

	return createdThread, nil
}

func extendedThreadDialogToSimpleMapper(tde *model.ThreadDialogExtended) *model.ThreadDialog {
	return &model.ThreadDialog{
		BaseModel:  shared.BaseModel{ID: tde.ID},
		ContactID:  tde.ContactID,
		ThreadID:   tde.ThreadID,
		ThreadRole: tde.ThreadRole,
		Via:        tde.Via,
	}
}

func (t *ThreadManagementService) initializeDirectThreadDialogs(ctx context.Context, uow store.UnitOfWork, threadID uuid.UUID, domainID int, from, to *shared.Peer, toIsBot bool) ([]*model.ThreadDialogExtended, error) {
	if from == nil || to == nil {
		return nil, errors.InvalidArgument("from and to peers is required", errors.WithID("service.thread_manager.initialize_direct_thread_dialogs"))
	}

	if uow == nil {
		return nil, errors.InvalidArgument("unit of work cannot be nil", errors.WithID("service.thread_manager.initialize_direct_thread_dialogs"))
	}

	if to.Identity == nil || from.Identity == nil {
		return nil, errors.InvalidArgument("from and to peers must have identity", errors.WithID("service.thread_manager.initialize_direct_thread_dialogs"))
	}

	if to.Identity.Name == "" || from.Identity.Name == "" {
		return nil, errors.InvalidArgument("from and to peers must have identity with non empty name", errors.WithID("service.thread_manager.initialize_direct_thread_dialogs"))
	}

	initiatorRole := model.RoleOwner
	peerRole := model.RoleOwner

	initiatorPermissions, err := getDefaultPermissionsByRole(initiatorRole)
	if err != nil {
		return nil, err
	}

	targetPermissions, err := getDefaultPermissionsByRole(peerRole)
	if err != nil {
		return nil, err
	}

	baseModel := shared.BaseModel{DomainID: domainID}

	// Via is the gate id, shared by the thread rather than owned by one peer. It
	// may arrive on either side (the external contact's header-derived via, or
	// the recipient peer's via). Resolve it once from whichever side carries it,
	// then persist it only on the external (non-bot) participant. Never write it
	// onto the bot: a stale via there makes ExtractExternalPeers address replies
	// to the bot's own subject id instead of the customer.
	gateVia := from.ResolveVia()
	if gateVia == nil || *gateVia == "" {
		gateVia = to.ResolveVia()
	}

	initiatorCreatedThreadDialog, err := uow.ThreadDialogStore().Create(ctx, &model.ThreadDialogExtended{
		BaseModel:   baseModel,
		ThreadID:    threadID,
		ContactID:   from.ID,
		ThreadRole:  initiatorRole,
		Permissions: *initiatorPermissions,
		Via:         gateVia,
		Settings:    model.BaseThreadSetting{Title: to.Identity.DisplayNameFor(from.Identity)},
	})
	if err != nil {
		return nil, err
	}

	targetVia := gateVia
	if toIsBot {
		targetVia = nil
	}

	targetCreatedThreadDialog, err := uow.ThreadDialogStore().Create(ctx, &model.ThreadDialogExtended{
		BaseModel:   baseModel,
		ThreadID:    threadID,
		ContactID:   to.ID,
		Via:         targetVia,
		ThreadRole:  peerRole,
		Permissions: *targetPermissions,
		IsBot:       toIsBot,
		AutoLeave:   false,
		Settings:    model.BaseThreadSetting{Title: from.Identity.DisplayNameFor(to.Identity)},
	})
	if err != nil {
		return nil, err
	}

	if toIsBot {
		t.log().DebugContext(ctx, "create thread: target is bot, pushing bot control stack",
			"thread_id", threadID,
			"member_id", targetCreatedThreadDialog.ID,
		)

		_, pushErr := uow.BotControl().Push(ctx, model.BotControlTransition{
			ThreadID:    threadID,
			NewMemberID: targetCreatedThreadDialog.ID,
			Reason:      model.BotControlReasonInitial,
		})
		if pushErr != nil {
			t.log().ErrorContext(ctx, "create thread: failed to push bot control stack",
				"thread_id", threadID,
				"member_id", targetCreatedThreadDialog.ID,
				"err", pushErr,
			)

			return nil, errors.Internal("failed to init bot control", errors.WithCause(pushErr))
		}

		t.log().DebugContext(ctx, "create thread: bot control stack pushed",
			"thread_id", threadID,
			"member_id", targetCreatedThreadDialog.ID,
		)

		if err = t.publishBotControlGranted(ctx, uow, targetCreatedThreadDialog, nil, 0, model.BotControlReasonInitial, false); err != nil {
			return nil, err
		}
	}

	return []*model.ThreadDialogExtended{initiatorCreatedThreadDialog, targetCreatedThreadDialog}, nil
}

func (t *ThreadManagementService) buildDirectThreadCreatedEvents(thread *model.Thread, from, to *shared.Peer) ([]ThreadEvent, error) {
	if thread == nil || from == nil || to == nil {
		return nil, errors.InvalidArgument("thread, from and to cannot be nil")
	}

	members := make([]*event.ThreadMember, 0, len(thread.Members))
	for _, member := range thread.Members {
		var memberID *uuid.UUID
		if member.ID != uuid.Nil {
			memberID = &member.ID
		}

		members = append(members, &event.ThreadMember{ID: memberID, ContactID: member.ContactID, Role: int(member.ThreadRole)})
	}

	events := []ThreadEvent{
		event.NewThreadCreatedBuilder().
			WithDomainID(int32(thread.DomainID)).
			WithCreatedAt(thread.CreatedAt).
			WithID(thread.ID).
			WithMembers(members).
			WithSubject(to.Identity.DisplayNameFor(from.Identity)).
			WithKind(thread.Kind.String()).
			WithRecipient(&event.Recipient{
				ID:   from.ID,
				Name: from.Identity.Name,
			}).
			Build(),
		event.NewThreadCreatedBuilder().
			WithDomainID(int32(thread.DomainID)).
			WithCreatedAt(thread.CreatedAt).
			WithID(thread.ID).
			WithMembers(members).
			WithSubject(from.Identity.DisplayNameFor(to.Identity)).
			WithKind(thread.Kind.String()).
			WithRecipient(&event.Recipient{
				ID:   to.ID,
				Name: to.Identity.Name,
			}).
			Build(),
	}

	return events, nil
}

func (t *ThreadManagementService) publishThreadCreatedEvents(ctx context.Context, uow store.UnitOfWork, events ...ThreadEvent) error {
	for _, e := range events {
		if err := uow.Outbox().Publish(ctx, e.Topic(), e); err != nil {
			return err
		}
	}

	return nil
}

func (t *ThreadManagementService) publishMemberEvent(ctx context.Context, uow store.UnitOfWork, e ThreadEvent) error {
	switch me := e.(type) {
	case *event.MemberJoined:
		participants, err := t.threadParticipants(ctx, uow, me.ThreadID)
		if err != nil {
			return err
		}

		me.Participants = participants
	case *event.MemberLeft:
		participants, err := t.threadParticipants(ctx, uow, me.ThreadID)
		if err != nil {
			return err
		}

		me.Participants = participants
	}

	return uow.Outbox().Publish(ctx, e.Topic(), e)
}

func (t *ThreadManagementService) threadParticipants(ctx context.Context, uow store.UnitOfWork, threadID uuid.UUID) ([]uuid.UUID, error) {
	members, err := uow.ThreadDialogStore().GetQuickView(ctx, &model.ThreadDialogStoreFilter{ThreadIDs: []uuid.UUID{threadID}})
	if err != nil {
		return nil, err
	}

	ids := make([]uuid.UUID, 0, len(members))
	for _, m := range members {
		ids = append(ids, m.ContactID)
	}

	return ids, nil
}

// botControlStackEntryToDialog builds a minimal ThreadDialogExtended from a BotControlStackEntry.
// Used after Pop to avoid an extra GetFullView round-trip when publishing granted events.
func botControlStackEntryToDialog(e *model.BotControlStackEntry) *model.ThreadDialogExtended {
	d := &model.ThreadDialogExtended{}
	d.ID = *e.MemberID
	d.DomainID = e.DomainID
	d.ThreadID = e.ThreadID
	d.ContactID = e.ContactID
	d.AutoLeave = e.AutoLeave

	return d
}

// positionAfterPush returns the stack position that was just pushed.
// prev is the entry that was top before the push (nil if stack was empty).
func positionAfterPush(prev *model.BotControlStackEntry) int {
	if prev == nil {
		return 0
	}

	return prev.Position + 1
}

// resolveAutoLeave returns true by default for bots unless explicitly overridden.
func resolveAutoLeave(override *bool) bool {
	if override != nil {
		return *override
	}

	return true
}

// subLookupTimeout bounds GetSub: it runs inside transactions that hold the
// thread row lock, so a slow contacts service must not stall the thread.
const subLookupTimeout = 500 * time.Millisecond

func (t *ThreadManagementService) lookupSub(ctx context.Context, contactID uuid.UUID, domainID int) (*int64, error) {
	ctx, cancel := context.WithTimeout(ctx, subLookupTimeout)
	defer cancel()

	return t.contactInfo.GetSub(ctx, contactID, domainID)
}

// publishBotControlGranted publishes a BotControlGranted event to the outbox.
// prev is the stack entry that was previously controlling (nil on initial activation).
// position is the new entry's stack position.
// isResume=true when returning control to a bot that was previously paused (Pop path).
// isResume=false when activating a newly added bot for the first time (Push path).
// collectThreadAgents returns the human operators still present in the thread —
// active, non-bot members that are not the owner (the owner is the client and
// must never be handed to consumers for removal). Failures are logged and
// downgraded to an empty result: enriching the event is best-effort and must
// not fail the control transition.
func (t *ThreadManagementService) collectThreadAgents(ctx context.Context, uow store.UnitOfWork, threadID uuid.UUID, domainID int) []event.BotControlAgent {
	members, err := uow.ThreadDialogStore().GetQuickView(ctx, &model.ThreadDialogStoreFilter{
		ThreadIDs:      []uuid.UUID{threadID},
		IncludeDeleted: false,
	})
	if err != nil {
		t.log().WarnContext(ctx, "failed to load members for bot control granted agents, skipping",
			"thread_id", threadID, "err", err)

		return nil
	}

	var agents []event.BotControlAgent

	for _, m := range members {
		if m == nil || !model.IsAgent(m.IsBot, m.ThreadRole) {
			continue
		}

		var sub *int64

		if t.contactInfo != nil && m.ContactID != uuid.Nil {
			if id, subErr := t.lookupSub(ctx, m.ContactID, domainID); subErr != nil {
				t.log().WarnContext(ctx, "failed to get sub for operator in granted event, skipping sub",
					"contact_id", m.ContactID, "err", subErr)
			} else {
				sub = id
			}
		}

		agents = append(agents, event.BotControlAgent{MemberID: m.ID, Sub: sub})
	}

	return agents
}

func (t *ThreadManagementService) publishBotControlGranted(ctx context.Context, uow store.UnitOfWork, dialog *model.ThreadDialogExtended, prev *model.BotControlStackEntry, position int, reason model.BotControlReason, isResume bool) error {
	var (
		prevMemberID *uuid.UUID
		prevPosition *int
		schemeID     *int64
		prevSchemeID *int64
	)

	if prev != nil {
		prevMemberID = prev.MemberID
		prevPosition = &prev.Position

		if t.contactInfo != nil && prev.ContactID != uuid.Nil {
			if id, err := t.lookupSub(ctx, prev.ContactID, dialog.DomainID); err != nil {
				t.log().WarnContext(ctx, "failed to get sub for previous bot in granted event, skipping", "contact_id", prev.ContactID, "err", err)
			} else {
				prevSchemeID = id
			}
		}
	}

	if t.contactInfo != nil && dialog.ContactID != uuid.Nil {
		if id, err := t.lookupSub(ctx, dialog.ContactID, dialog.DomainID); err != nil {
			t.log().WarnContext(ctx, "failed to get sub for bot control granted, skipping", "contact_id", dialog.ContactID, "err", err)
		} else {
			schemeID = id
		}
	}

	// Emit an explicit release for the bot that just lost control, before the
	// grant. Previously only /close published released, so consumers had to
	// INFER "stop the old bot" from granted.PreviousMemberID by probing a live
	// connection — a latency-dependent heuristic that let a superseded bot keep
	// running. Publishing released here covers every hand-off that moves control
	// to a new bot (AddMember, Transfer, RemoveMember, CompleteBotControl).
	if prevMemberID != nil {
		if err := t.publishBotControlReleased(ctx, uow, dialog.ThreadID, *prevMemberID, prev.ContactID, prev.Position, dialog.DomainID, &dialog.ID, reason); err != nil {
			return err
		}
	}

	// Control is moving (back) to a bot. Bots carry auto_leave and drop off the
	// thread on pop, but any human operator that was handling the thread stays.
	// Attach the lingering operators (non-bot, non-owner members) so consumers
	// can RemoveMember them. Owner is the client and must never be touched.
	agents := t.collectThreadAgents(ctx, uow, dialog.ThreadID, dialog.DomainID)

	e := &event.BotControlGranted{
		ThreadID:         dialog.ThreadID,
		DomainID:         int32(dialog.DomainID),
		MemberID:         dialog.ID,
		ContactID:        dialog.ContactID,
		Position:         position,
		AutoLeave:        dialog.AutoLeave,
		Reason:           string(reason),
		IsResume:         isResume,
		PreviousPosition: prevPosition,
		PreviousMemberID: prevMemberID,
		Sub:              schemeID,
		ReleasedSub:      prevSchemeID,
		Agents:           agents,
		OccurredAt:       time.Now().UTC(),
	}

	t.log().DebugContext(ctx, "publishing bot.control.granted to outbox",
		"topic", e.Topic(),
		"thread_id", e.ThreadID,
		"member_id", e.MemberID,
		"reason", e.Reason,
		"is_resume", e.IsResume,
	)

	if err := uow.Outbox().Publish(ctx, e.Topic(), e); err != nil {
		t.log().ErrorContext(ctx, "failed to publish bot.control.granted to outbox",
			"topic", e.Topic(),
			"thread_id", e.ThreadID,
			"member_id", e.MemberID,
			"err", err,
		)

		return err
	}

	t.log().DebugContext(ctx, "bot.control.granted published to outbox",
		"topic", e.Topic(),
		"thread_id", e.ThreadID,
		"member_id", e.MemberID,
	)

	return nil
}

func (t *ThreadManagementService) publishBotControlReleased(ctx context.Context, uow store.UnitOfWork, threadID, memberID, contactID uuid.UUID, position, domainID int, nextMemberID *uuid.UUID, reason model.BotControlReason) error {
	if memberID == uuid.Nil {
		return nil
	}

	var sub *int64

	if t.contactInfo != nil && contactID != uuid.Nil {
		if id, err := t.lookupSub(ctx, contactID, domainID); err != nil {
			t.log().WarnContext(ctx, "failed to get sub for bot control released, skipping", "contact_id", contactID, "err", err)
		} else {
			sub = id
		}
	}

	e := &event.BotControlReleased{
		ThreadID:     threadID,
		DomainID:     int32(domainID),
		MemberID:     memberID,
		Position:     position,
		Reason:       string(reason),
		NextMemberID: nextMemberID,
		Sub:          sub,
		OccurredAt:   time.Now().UTC(),
	}

	t.log().DebugContext(ctx, "publishing bot.control.released to outbox",
		"topic", e.Topic(),
		"thread_id", e.ThreadID,
		"member_id", e.MemberID,
		"reason", e.Reason,
		"next_member_id", e.NextMemberID,
	)

	if err := uow.Outbox().Publish(ctx, e.Topic(), e); err != nil {
		t.log().ErrorContext(ctx, "failed to publish bot.control.released to outbox",
			"topic", e.Topic(),
			"thread_id", e.ThreadID,
			"member_id", e.MemberID,
			"err", err,
		)

		return err
	}

	t.log().DebugContext(ctx, "bot.control.released published to outbox",
		"topic", e.Topic(),
		"thread_id", e.ThreadID,
		"member_id", e.MemberID,
	)

	return nil
}
