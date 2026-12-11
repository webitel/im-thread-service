package service

import (
	"context"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/event"
	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/domain/shared"
	"github.com/webitel/im-thread-service/internal/service/dto"
	"github.com/webitel/im-thread-service/internal/store"
)

const errIDMergeContactThreads = "service.thread_manager.merge_contact_threads"

// MergeContactThreads hands the thread membership of a guest (source) contact
// over to the authenticated (target) contact it was linked to. Every source
// thread is handed over in its own transaction and stays THE SAME thread (the
// survivor): the bot flow and the history continue. Older direct threads of
// the target with the same bot are absorbed into the survivor: closed,
// read-only, their history shown in the survivor.
//
// Idempotent: a thread an earlier call already handed over is reported with
// AlreadyDone and nothing is written again, so the caller may retry after a
// partial failure.
func (t *ThreadManagementService) MergeContactThreads(ctx context.Context, req *dto.MergeContactThreadsRequest) ([]*model.ThreadMergeResult, error) {
	if req == nil {
		return nil, errors.InvalidArgument("request cannot be nil", errors.WithID(errIDMergeContactThreads))
	}

	if req.DomainID <= 0 {
		return nil, errors.InvalidArgument("domain id is required", errors.WithID(errIDMergeContactThreads))
	}

	if req.SourceContactID == uuid.Nil || req.TargetContactID == uuid.Nil {
		return nil, errors.InvalidArgument("source and target contacts are required", errors.WithID(errIDMergeContactThreads))
	}

	if req.SourceContactID == req.TargetContactID {
		return nil, errors.InvalidArgument("source and target contacts must differ", errors.WithID(errIDMergeContactThreads))
	}

	// The merge acts for the service, not for the end user whose JWT the
	// gateway may propagate: events and provider calls must not carry it.
	ctx = model.WithoutJWTPayload(ctx)

	log := t.log().With("operation", errIDMergeContactThreads,
		"source_contact_id", req.SourceContactID, "target_contact_id", req.TargetContactID)

	sources, err := t.uow.ThreadMerges().ListSources(ctx, req.DomainID, req.SourceContactID, req.TargetContactID)
	if err != nil {
		return nil, err
	}

	results := make([]*model.ThreadMergeResult, 0, len(sources))

	for _, src := range sources {
		res, systemMessages, err := t.mergeSourceThread(ctx, req, src)
		if err != nil {
			log.ErrorContext(ctx, "merging source thread", "thread_id", src.ThreadID, "err", err)

			return nil, err
		}

		if res == nil {
			continue
		}

		results = append(results, res)

		// After commit, as every membership change does.
		t.dispatchSystemMessages(ctx, systemMessages)

		if !res.AlreadyDone && t.contactIDs != nil {
			t.contactIDs.IdentifyNewThread(ctx, res.SurvivorThreadID, req.DomainID)
		}

		log.InfoContext(ctx, "contact threads merged",
			"survivor_thread_id", res.SurvivorThreadID,
			"absorbed_thread_ids", res.AbsorbedThreadIDs,
			"already_done", res.AlreadyDone)
	}

	return results, nil
}

// errMergeLockSetChanged rolls a merge transaction back when, under the locks,
// a thread to absorb shows up that was not locked in the id-ordered pass.
var errMergeLockSetChanged = errors.New("threads to absorb changed before the locks were granted")

// maxMergeLockAttempts bounds the re-runs of a merge transaction whose set of
// threads to absorb grew while it waited for the locks.
const maxMergeLockAttempts = 3

// mergeSourceThread hands one source thread over in one transaction. A nil
// result means the source left the thread meanwhile and there is nothing to do.
//
// Every thread involved (survivor and the ones to absorb) is row-locked in a
// single pass in id order, so concurrent merges never lock out of order. The
// set is read before the locks; when it grew meanwhile, the transaction rolls
// back and re-runs with the grown set locked up front.
func (t *ThreadManagementService) mergeSourceThread(ctx context.Context, req *dto.MergeContactThreadsRequest, src *model.ThreadMergeSource) (*model.ThreadMergeResult, []*model.Message, error) {
	lockSet := []uuid.UUID{src.ThreadID}

	for attempt := 1; ; attempt++ {
		result, messages, grown, err := t.mergeSourceThreadTx(ctx, req, src, lockSet, attempt == maxMergeLockAttempts)
		if errors.Is(err, errMergeLockSetChanged) && attempt < maxMergeLockAttempts {
			lockSet = append(lockSet, grown...)

			continue
		}

		return result, messages, err
	}
}

// mergeSourceThreadTx runs one attempt of mergeSourceThread. With lastAttempt,
// threads that appeared after the locks are left for a later merge instead of
// failing the attempt.
func (t *ThreadManagementService) mergeSourceThreadTx(
	ctx context.Context,
	req *dto.MergeContactThreadsRequest,
	src *model.ThreadMergeSource,
	lockSet []uuid.UUID,
	lastAttempt bool,
) (*model.ThreadMergeResult, []*model.Message, []uuid.UUID, error) {
	var (
		result         *model.ThreadMergeResult
		systemMessages []*model.Message
		grown          []uuid.UUID
	)

	err := t.uow.WithinTransaction(ctx, func(ctx context.Context, uow store.UnitOfWork) error {
		result, systemMessages, grown = nil, nil, nil

		merges := uow.ThreadMerges()

		candidates, err := t.listAbsorbable(ctx, uow, req, src)
		if err != nil {
			return err
		}

		// Lock order: thread rows by id in one pass, then thread_dialog (same as Send).
		locked := make(map[uuid.UUID]bool, len(lockSet)+len(candidates))
		if err = lockThreads(ctx, uow, locked, append(slices.Clone(lockSet), candidates...)); err != nil {
			return err
		}

		// Re-check under the locks: a retry or a concurrent call may have done it.
		sourceDialog, err := merges.FindDialog(ctx, src.ThreadID, req.SourceContactID)
		if err != nil {
			return err
		}

		targetDialog, err := merges.FindDialog(ctx, src.ThreadID, req.TargetContactID)
		if err != nil {
			return err
		}

		if sourceDialog == nil {
			if targetDialog == nil {
				return nil
			}

			absorbed, err := merges.ListAbsorbed(ctx, src.ThreadID, req.TargetContactID)
			if err != nil {
				return err
			}

			result = &model.ThreadMergeResult{SurvivorThreadID: src.ThreadID, AbsorbedThreadIDs: absorbed, AlreadyDone: true}

			return nil
		}

		// The set may have changed before the locks were granted.
		current, err := t.listAbsorbable(ctx, uow, req, src)
		if err != nil {
			return err
		}

		// Checked under the thread lock (AddMember takes it too): a survivor
		// shared with anyone else must not expose the target's older history.
		if len(current) > 0 {
			canAbsorb, err := t.survivorCanAbsorb(ctx, uow, req, src)
			if err != nil {
				return err
			}

			if !canAbsorb {
				current = nil
			}
		}

		absorbable := make([]uuid.UUID, 0, len(current))

		for _, id := range current {
			if locked[id] {
				absorbable = append(absorbable, id)
			} else {
				grown = append(grown, id)
			}
		}

		if len(grown) > 0 && !lastAttempt {
			return errMergeLockSetChanged
		}

		if len(grown) > 0 {
			t.log().WarnContext(ctx, "threads to absorb appeared after the locks, left for a later merge",
				"survivor_thread_id", src.ThreadID, "thread_ids", grown)
		}

		joined := targetDialog == nil
		if joined {
			if targetDialog, err = t.handOverMembership(ctx, uow, req, sourceDialog); err != nil {
				return err
			}
		}

		leaveReason := model.LeaveReasonIdentityLinked
		if err = uow.ThreadDialogStore().Delete(ctx, sourceDialog.ID, &leaveReason); err != nil {
			return err
		}

		if err = t.tagHooks.OnMemberLeft(ctx, uow, src.ThreadID, req.SourceContactID); err != nil {
			return err
		}

		result = &model.ThreadMergeResult{SurvivorThreadID: src.ThreadID, AbsorbedThreadIDs: make([]uuid.UUID, 0, len(absorbable))}

		for _, absorbedID := range absorbable {
			messages, absorbed, err := t.absorbThread(ctx, uow, req, src.ThreadID, absorbedID)
			if err != nil {
				return err
			}

			if absorbed {
				result.AbsorbedThreadIDs = append(result.AbsorbedThreadIDs, absorbedID)
				systemMessages = append(systemMessages, messages...)
			}
		}

		linked, err := t.sendIdentityLinkedSystemMessage(ctx, uow, req, sourceDialog, targetDialog, result.AbsorbedThreadIDs, joined)
		if err != nil {
			return err
		}

		systemMessages = append(systemMessages, linked)

		return nil
	})
	if err != nil {
		return nil, nil, grown, err
	}

	return result, systemMessages, nil, nil
}

func (t *ThreadManagementService) listAbsorbable(ctx context.Context, uow store.UnitOfWork, req *dto.MergeContactThreadsRequest, src *model.ThreadMergeSource) ([]uuid.UUID, error) {
	if src.BotContactID == nil || src.Kind != model.ThreadDirect {
		// only a direct thread with a bot absorbs (see survivorCanAbsorb)
		return nil, nil
	}

	return uow.ThreadMerges().ListAbsorbable(ctx, req.DomainID, src.ThreadID, req.TargetContactID, *src.BotContactID)
}

// operatorLookupTimeout bounds one operator check of a survivor member: it
// runs inside the transaction that holds the thread row locks.
const operatorLookupTimeout = 500 * time.Millisecond

// survivorCanAbsorb reports whether the source thread may absorb the target's
// older threads: the survivor's history (absorbed threads included, see
// mergedThreadIDsFilter) is readable by every member, so it MUST be a direct
// thread whose active members are only the guest (source), the target, bots
// and operators (Webitel users). Any other member, e.g. a contact the guest
// invited, would read the target's older history: the membership is still
// handed over, but nothing is absorbed. An unresolved member counts as
// foreign (fail closed).
func (t *ThreadManagementService) survivorCanAbsorb(ctx context.Context, uow store.UnitOfWork, req *dto.MergeContactThreadsRequest, src *model.ThreadMergeSource) (bool, error) {
	log := t.log().With("operation", errIDMergeContactThreads, "survivor_thread_id", src.ThreadID)

	if src.Kind != model.ThreadDirect {
		log.WarnContext(ctx, "survivor is not a direct thread, nothing absorbed", "kind", src.Kind)

		return false, nil
	}

	members, err := uow.ThreadDialogStore().GetQuickView(ctx, &model.ThreadDialogStoreFilter{
		ThreadIDs: []uuid.UUID{src.ThreadID},
		DomainID:  req.DomainID,
	})
	if err != nil {
		return false, err
	}

	for _, m := range members {
		if m == nil || m.IsBot || m.ContactID == req.SourceContactID || m.ContactID == req.TargetContactID {
			continue
		}

		if t.isOperator(ctx, m.ContactID, req.DomainID) {
			continue
		}

		log.WarnContext(ctx, "survivor has a member other than the guest, bots and operators, nothing absorbed",
			"member_contact_id", m.ContactID)

		return false, nil
	}

	return true, nil
}

// isOperator reports whether the contact is a Webitel user; false when it
// cannot be resolved.
func (t *ThreadManagementService) isOperator(ctx context.Context, contactID uuid.UUID, domainID int) bool {
	if t.contactInfo == nil {
		return false
	}

	ctx, cancel := context.WithTimeout(ctx, operatorLookupTimeout)
	defer cancel()

	ok, err := t.contactInfo.IsOperator(ctx, contactID, domainID)
	if err != nil {
		t.log().WarnContext(ctx, "resolving survivor member, treated as foreign", "contact_id", contactID, "err", err)

		return false
	}

	return ok
}

// mergeDomainID32 narrows the domain id to the int32 of the message and
// event contracts; fails instead of silently wrapping.
func mergeDomainID32(domainID int) (int32, error) {
	if domainID < math.MinInt32 || domainID > math.MaxInt32 {
		return 0, errors.InvalidArgument("domain id is out of int32 range", errors.WithID(errIDMergeContactThreads))
	}

	return int32(domainID), nil
}

// lockThreads row-locks the threads not locked yet, in id order.
func lockThreads(ctx context.Context, uow store.UnitOfWork, locked map[uuid.UUID]bool, ids []uuid.UUID) error {
	pending := make([]uuid.UUID, 0, len(ids))

	for _, id := range ids {
		if !locked[id] && !slices.Contains(pending, id) {
			pending = append(pending, id)
		}
	}

	slices.SortFunc(pending, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })

	for _, id := range pending {
		if err := uow.ThreadStore().LockForUpdate(ctx, id); err != nil {
			return err
		}

		locked[id] = true
	}

	return nil
}

// handOverMembership creates the target's membership as a copy of the
// source's: same role, channel, permissions and settings, the read/delivered
// horizons and the source's tags. InvitedBy stays nil so the target is the
// thread's customer (founder) for conversations.
func (t *ThreadManagementService) handOverMembership(ctx context.Context, uow store.UnitOfWork, req *dto.MergeContactThreadsRequest, source *model.ThreadDialogExtended) (*model.ThreadDialogExtended, error) {
	now := time.Now().UTC()

	target, err := uow.ThreadDialogStore().Create(ctx, &model.ThreadDialogExtended{
		BaseModel: shared.BaseModel{
			DomainID:  source.DomainID,
			CreatedAt: now,
			UpdatedAt: now,
		},
		ThreadID:    source.ThreadID,
		ContactID:   req.TargetContactID,
		ThreadRole:  source.ThreadRole,
		Via:         source.Via,
		Permissions: source.Permissions,
		Settings:    source.Settings,
	})
	if err != nil {
		return nil, err
	}

	merges := uow.ThreadMerges()

	if err = merges.CopyMemberState(ctx, source.ID, target.ID); err != nil {
		return nil, err
	}

	if err = merges.CopyTags(ctx, source.ThreadID, source.ContactID, target.ThreadID, target.ContactID); err != nil {
		return nil, err
	}

	return target, nil
}

// absorbThread closes one direct thread of the target and folds it into the
// survivor. It reports false when the target is no longer an active member.
func (t *ThreadManagementService) absorbThread(ctx context.Context, uow store.UnitOfWork, req *dto.MergeContactThreadsRequest, survivorID, absorbedID uuid.UUID) ([]*model.Message, bool, error) {
	merges := uow.ThreadMerges()

	member, err := merges.FindDialog(ctx, absorbedID, req.TargetContactID)
	if err != nil || member == nil {
		return nil, false, err
	}

	domainID := member.DomainID
	if domainID <= 0 {
		domainID = req.DomainID
	}

	domainID32, err := mergeDomainID32(domainID)
	if err != nil {
		return nil, false, err
	}

	// Stop every bot of the thread: flow_manager ends the session on client_leave.
	if err = t.stopBotControl(ctx, uow, absorbedID, member.ID, domainID); err != nil {
		return nil, false, err
	}

	conv, err := uow.Conversations().FindOpen(ctx, absorbedID, domainID)

	switch {
	case err == nil:
		if _, err = uow.Conversations().Close(ctx, conv.ID, domainID, model.ConversationCloseReasonThreadMerged); err != nil && !errors.Is(err, store.ErrConversationNotFound) {
			return nil, false, err
		}
	case !errors.Is(err, store.ErrConversationNotFound):
		return nil, false, err
	}

	// Read before the target leaves, so the target still receives both messages.
	receivers, err := uow.ThreadDialogStore().GetQuickView(ctx, &model.ThreadDialogStoreFilter{ThreadIDs: []uuid.UUID{absorbedID}})
	if err != nil {
		return nil, false, errors.Internal("search of members failed", errors.WithCause(err))
	}

	// The target's tags follow it to the survivor before they are dropped here.
	if err = merges.CopyTags(ctx, absorbedID, req.TargetContactID, survivorID, req.TargetContactID); err != nil {
		return nil, false, err
	}

	leaveReason := model.LeaveReasonThreadMerged
	if err = uow.ThreadDialogStore().Delete(ctx, member.ID, &leaveReason); err != nil {
		return nil, false, err
	}

	if err = t.tagHooks.OnMemberLeft(ctx, uow, absorbedID, req.TargetContactID); err != nil {
		return nil, false, err
	}

	// No member_removed here: thread_merged already tells why the target left,
	// and a "Member removed" line from the target itself only adds noise to the
	// merged history. member.left is still published, anchored to thread_merged.
	mergedMetadata := map[string]any{
		"survivor_thread_id": survivorID.String(),
		"absorbed_thread_id": absorbedID.String(),
	}

	merged, err := t.sendThreadSystemMessage(ctx, uow, &model.Message{
		IdempotencyKey: uuid.NewString(),
		ThreadID:       absorbedID,
		DomainID:       domainID32,
		To:             receivers,
		Type:           model.MessageTypeSystem,
		Body:           "Conversation continued in another thread",
		Metadata:       model.BuildMetadata("Conversation continued in another thread", nil),
		System: &model.MessageSystem{
			Type:     threadMergedSystemMessageType,
			Metadata: mergedMetadata,
		},
		SenderID: req.TargetContactID,
		From:     shared.Peer{ID: req.TargetContactID, Type: shared.PeerContact},
		SendTo:   shared.Peer{ID: req.TargetContactID, Type: shared.PeerContact},
	})
	if err != nil {
		return nil, false, errors.Internal("failed to send system message", errors.WithCause(err))
	}

	leftMetadata := map[string]any{
		"survivor_thread_id": survivorID.String(),
		"absorbed_thread_id": absorbedID.String(),
		"removed_member_id":  member.ID.String(),
		"leave_reason":       leaveReason,
	}

	if err = t.publishMemberEvent(ctx, uow, &event.MemberLeft{
		MessageID:  merged.ID,
		ThreadID:   absorbedID,
		DomainID:   domainID32,
		ContactID:  req.TargetContactID,
		OccurredAt: merged.CreatedAt,
		System:     event.NewSystemPayload(threadMergedSystemMessageType, leftMetadata),
	}); err != nil {
		return nil, false, err
	}

	if err = merges.MergeThreadData(ctx, absorbedID, survivorID); err != nil {
		return nil, false, err
	}

	if err = merges.Record(ctx, &model.ThreadMerge{
		AbsorbedThreadID: absorbedID,
		SurvivorThreadID: survivorID,
		DomainID:         domainID,
		SourceContactID:  req.SourceContactID,
		TargetContactID:  req.TargetContactID,
	}); err != nil {
		return nil, false, err
	}

	participants := make([]uuid.UUID, 0, len(receivers))
	for _, r := range receivers {
		participants = append(participants, r.ContactID)
	}

	mergedEvent := &event.ThreadMerged{
		SurvivorThreadID: survivorID,
		AbsorbedThreadID: absorbedID,
		DomainID:         domainID32,
		ContactID:        req.TargetContactID,
		OccurredAt:       time.Now().UTC(),
		Participants:     participants,
	}

	if err = uow.Outbox().Publish(ctx, mergedEvent.Topic(), mergedEvent); err != nil {
		return nil, false, err
	}

	return []*model.Message{merged}, true, nil
}

// stopBotControl empties the bot control stack of a thread that is being
// closed and leaves it without a controller. Unlike /close (ReleaseBotControl),
// no bot below the top is granted control: the thread is read-only from now
// on. Only the active controller gets bot.control.released (client_leave).
func (t *ThreadManagementService) stopBotControl(ctx context.Context, uow store.UnitOfWork, threadID, initiatorMemberID uuid.UUID, domainID int) error {
	bots := uow.BotControl()

	stack, err := bots.GetStack(ctx, threadID)
	if err != nil {
		return err
	}

	var (
		triggeredBy = &initiatorMemberID
		active      *model.BotControlStackEntry
	)

	for i := len(stack) - 1; i >= 0; i-- {
		entry := stack[i]
		if entry == nil || entry.MemberID == nil {
			continue
		}

		if active == nil {
			active = entry
		}

		if _, err = bots.Pop(ctx, threadID, *entry.MemberID, model.BotControlReasonClientLeave, triggeredBy); err != nil {
			return err
		}
	}

	// A controller without a stack entry (legacy data, owner-bot fallback).
	cleared, err := bots.ClearController(ctx, threadID)
	if err != nil {
		return err
	}

	switch {
	case active != nil:
		return t.publishBotControlReleased(ctx, uow, threadID, *active.MemberID, active.ContactID, active.Position, domainID, nil, model.BotControlReasonClientLeave)
	case cleared != nil:
		return t.publishBotControlReleased(ctx, uow, threadID, *cleared, uuid.Nil, 0, domainID, nil, model.BotControlReasonClientLeave)
	default:
		return nil
	}
}

// sendIdentityLinkedSystemMessage writes the identity_linked message in the
// survivor, authored by the target's new membership (like transferred is
// authored by a member, never by the bot) and sent to every active member,
// the bot included. It publishes member.left for the source and, when the
// target was not a member before, member.joined for the target. Metadata
// values are strings only (call_center and flow_manager read them as such).
func (t *ThreadManagementService) sendIdentityLinkedSystemMessage(
	ctx context.Context,
	uow store.UnitOfWork,
	req *dto.MergeContactThreadsRequest,
	source, target *model.ThreadDialogExtended,
	absorbed []uuid.UUID,
	joined bool,
) (*model.Message, error) {
	receivers, err := uow.ThreadDialogStore().GetQuickView(ctx, &model.ThreadDialogStoreFilter{ThreadIDs: []uuid.UUID{source.ThreadID}})
	if err != nil {
		return nil, errors.Internal("search of members failed", errors.WithCause(err))
	}

	absorbedIDs := make([]string, 0, len(absorbed))
	for _, id := range absorbed {
		absorbedIDs = append(absorbedIDs, id.String())
	}

	metadata := map[string]any{
		"source_member_id":    source.ID.String(),
		"source_contact_id":   req.SourceContactID.String(),
		"source_sub":          req.SourceSub,
		"source_iss":          req.SourceIss,
		"target_member_id":    target.ID.String(),
		"target_contact_id":   req.TargetContactID.String(),
		"target_sub":          req.TargetSub,
		"target_iss":          req.TargetIss,
		"target_name":         req.TargetName,
		"absorbed_thread_ids": strings.Join(absorbedIDs, ","),
		"app_id":              req.AppID,
	}

	body := "Anonymous user logged in"
	if req.TargetName != "" {
		body += " as " + req.TargetName
	}

	domainID := target.DomainID
	if domainID <= 0 {
		domainID = req.DomainID
	}

	domainID32, err := mergeDomainID32(domainID)
	if err != nil {
		return nil, err
	}

	saved, err := t.sendThreadSystemMessage(ctx, uow, &model.Message{
		IdempotencyKey: uuid.NewString(),
		ThreadID:       source.ThreadID,
		DomainID:       domainID32,
		To:             receivers,
		Type:           model.MessageTypeSystem,
		Body:           body,
		Metadata:       model.BuildMetadata(body, nil),
		System: &model.MessageSystem{
			Type:     identityLinkedSystemMessageType,
			Metadata: metadata,
		},
		SenderID: req.TargetContactID,
		From:     shared.Peer{ID: req.TargetContactID, Type: shared.PeerContact},
		SendTo:   shared.Peer{ID: req.TargetContactID, Type: shared.PeerContact},
		Member: &model.ThreadDialog{
			BaseModel:  shared.BaseModel{ID: target.ID},
			ContactID:  target.ContactID,
			ThreadID:   target.ThreadID,
			ThreadRole: target.ThreadRole,
		},
	})
	if err != nil {
		return nil, errors.Internal("failed to send system message", errors.WithCause(err))
	}

	leftMetadata := make(map[string]any, len(metadata)+1)
	for k, v := range metadata {
		leftMetadata[k] = v
	}

	leftMetadata["leave_reason"] = model.LeaveReasonIdentityLinked

	if err = t.publishMemberEvent(ctx, uow, &event.MemberLeft{
		MessageID:  saved.ID,
		ThreadID:   source.ThreadID,
		DomainID:   domainID32,
		ContactID:  req.SourceContactID,
		OccurredAt: saved.CreatedAt,
		System:     event.NewSystemPayload(identityLinkedSystemMessageType, leftMetadata),
	}); err != nil {
		return nil, err
	}

	if joined {
		if err = t.publishMemberEvent(ctx, uow, &event.MemberJoined{
			MessageID:  saved.ID,
			ThreadID:   source.ThreadID,
			DomainID:   domainID32,
			ContactID:  req.TargetContactID,
			OccurredAt: saved.CreatedAt,
			System:     event.NewSystemPayload(identityLinkedSystemMessageType, metadata),
		}); err != nil {
			return nil, err
		}
	}

	return saved, nil
}
