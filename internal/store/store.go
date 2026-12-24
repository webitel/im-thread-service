package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/webitel/im-thread-service/internal/domain/event"
	"github.com/webitel/im-thread-service/internal/domain/model"
	queryobject "github.com/webitel/im-thread-service/internal/store/query_object"
)

// ErrReplyTargetNotFound is returned by MessageStore.GetReplyPreview when no
// message matches the requested id and domain.
var ErrReplyTargetNotFound = errors.New("reply target message not found")

// ErrReactionNotAllowed is returned by MessageReactionStore.SetReaction when the
// reactor may not react: the message does not exist in the domain, is deleted,
// or the reactor is not an active member holding can_react_messages.
var ErrReactionNotAllowed = errors.New("reaction not allowed")

// ErrMessageNotVisible is returned by MessageRevisionStore.Search when the
// message does not exist in the domain or the caller is not an active member
// or active preview owner of its thread.
var ErrMessageNotVisible = errors.New("message not visible to caller")

// ErrFileNotVisible is returned by FileAccessStore.Find when no message of the
// domain carrying the file is readable by the caller.
var ErrFileNotVisible = errors.New("file not visible to caller")

// ErrPreviewNotActive is returned by ThreadPreviewStore when no active preview
// (revoked_at is null and expires_at > now()) matches, or it is no longer active.
var ErrPreviewNotActive = errors.New("thread preview is not active")

var (
	ErrConversationNotFound       = errors.New("conversation: not found")
	ErrConversationBeginNil       = errors.New("conversation: begin returned null")
	ErrConversationFlowLostNoRows = errors.New("conversation: zero rows closed during flow closed")
)

type Store interface {
	Messages() MessageStore
	Outbox() OutboxStore
	ThreadDialog() ThreadDialogStore
	Thread() ThreadStore
	BotControl() BotControlStore
}

type MessageStore interface {
	SaveMessage(ctx context.Context, msg *model.Message) (*model.Message, error)
	GetReplyPreview(ctx context.Context, id uuid.UUID, domainID int32) (*model.ReplyToPreview, error)
	SaveDocuments(ctx context.Context, messageID uuid.UUID, docs []*model.MessageDocument) ([]*model.MessageDocument, error)

	// FileIDsBoundToOtherThreads returns the subset of fileIDs that already
	// appear in a message of some thread other than threadID and in none of
	// threadID's messages. A file never used, or already used in threadID,
	// is not returned, so a fresh upload and a resend within the same thread
	// both pass.
	FileIDsBoundToOtherThreads(ctx context.Context, fileIDs []int64, threadID uuid.UUID) ([]int64, error)

	// CopyAttachments duplicates every document and image row of sourceID onto
	// targetID. Nothing is re-uploaded: the copies reference the same stored
	// files by file_id.
	CopyAttachments(ctx context.Context, sourceID, targetID uuid.UUID) error

	// LoadForwardSources splits the requested ids into the messages callerID may
	// forward, with their content already assembled, and the ones left out with
	// the reason for each: ids that do not exist or that the caller cannot read
	// come back as not_found, deleted messages as already_deleted, sources in a
	// chat the caller has left as chat_closed and types that cannot be forwarded
	// as not_allowed. Every requested id lands in exactly one
	// half; an empty sources half is not an error at this layer. Sources come
	// back oldest-first so copies keep the original order.
	LoadForwardSources(ctx context.Context, ids []uuid.UUID, callerID uuid.UUID, domainID int32) (*model.MessageForwardSources, error)

	SaveMessageContact(ctx context.Context, msg *model.Message) (*model.Message, error)
	SaveMessageLocation(ctx context.Context, msg *model.Message) (*model.Message, error)
	SaveInteractiveMessage(ctx context.Context, msg *model.Message) (*model.Message, error)
	SaveSystemMessage(ctx context.Context, msg *model.Message) (*model.Message, error)

	EditMessage(ctx context.Context, msg *model.Message) (*model.Message, error)

	// DeleteMessages soft-deletes the given messages on behalf of deleterID.
	// Only messages authored by the deleter, in threads the deleter is still a
	// member of and still holds can_delete_messages in, are affected, so one
	// batch may be partly refused. Every requested id lands in exactly one half
	// of the result: Deleted for the ones this call removed, Skipped for the
	// rest, each with the reason. An all-skipped batch is not an error at this
	// layer.
	DeleteMessages(ctx context.Context, ids []uuid.UUID, deleterID uuid.UUID) (*model.MessageDeleteResult, error)

	// ReplaceFailedMessage soft-deletes originalID on behalf of actorID and
	// records replacementID as its retry. It only applies to a live, retryable
	// message of threadID that actorID really authored (origin_sender for a
	// send_as message) and that failed for at least one recipient; anything
	// else returns InvalidArgument. The row is locked, so a concurrent second
	// retry of the same message fails instead of replacing it twice.
	ReplaceFailedMessage(ctx context.Context, originalID, replacementID, threadID, actorID uuid.UUID) (*model.Message, error)

	// GetRetryTarget reads the state of a retry_of candidate without locking it,
	// for the cheap check before a send has side effects; nil when no such
	// message exists in the domain.
	GetRetryTarget(ctx context.Context, id uuid.UUID, domainID int32) (*model.RetryTarget, error)
}

// MessageStatusStore tracks message delivery state. Read/delivered are
// monotonic watermarks on im_thread.thread_dialog (last_read_message_id /
// last_delivered_message_id); only failures are stored per-recipient in
// im_message.message_errors. Duplicate and out-of-order receipts change
// nothing and return no changes.
type MessageStatusStore interface {
	// InsertSent bumps each recipient's unread counter within the message-save
	// transaction. SENT is implied by the message's existence, so no per-message
	// status row is written.
	InsertSent(ctx context.Context, msg *model.Message, recipientIDs []uuid.UUID) error

	// MarkDelivered advances each recipient's delivered watermark and returns
	// the synthesized changes for fan-out.
	MarkDelivered(ctx context.Context, receipts []*model.StatusReceipt) ([]*model.StatusChange, error)

	// MarkRead applies read receipts with read-up-to semantics and returns
	// the rows that actually changed.
	MarkRead(ctx context.Context, receipts []*model.ReadReceipt) ([]*model.StatusChange, error)

	// MarkFailed applies failure receipts (sent -> failed only) and returns
	// the rows that actually changed.
	MarkFailed(ctx context.Context, receipts []*model.StatusReceipt) ([]*model.StatusChange, error)

	// MarkUnreportedFailed records failures only for recipients without an
	// error row yet; an existing (channel-reported) failure is left untouched.
	MarkUnreportedFailed(ctx context.Context, receipts []*model.StatusReceipt) ([]*model.StatusChange, error)

	// ReadUnread returns the denormalized unread_count per thread for the
	// member, read straight from thread_dialog (no message scan). Threads with
	// no active row for the member are omitted.
	ReadUnread(ctx context.Context, domainID int32, memberID uuid.UUID, threadIDs []uuid.UUID) (map[uuid.UUID]int64, error)

	// ReadMemberStates returns per-member delivery/read horizons; shared with
	// GetThreadUpdates, used to derive inbox/outbox watermarks.
	ReadMemberStates(ctx context.Context, domainID int32, memberID uuid.UUID, threadIDs []uuid.UUID) (map[uuid.UUID][]model.MemberReadState, error)

	// UnreadSummary returns the member's denormalized unread totals across the
	// threads they are still an active participant of: the number of chats with
	// unread messages and the total number of unread messages.
	UnreadSummary(ctx context.Context, domainID int32, memberID uuid.UUID) (model.UnreadSummary, error)

	// RecountUnread recomputes unread_count for the threads' active dialogs from
	// their read horizons; called after deleting messages in the same transaction.
	RecountUnread(ctx context.Context, threadIDs []uuid.UUID) error

	// ReconcileUnread recomputes unread_count for every active dialog from the
	// read horizon (optionally scoped to a domain). Drift safety net for a
	// periodic job; returns the number of rows updated.
	ReconcileUnread(ctx context.Context, domainID int32) (int64, error)
}

type OutboxStore interface {
	Publish(ctx context.Context, topic string, event event.Outboxer) error
	Cleanup(ctx context.Context, opt *model.OutboxCleanupOptions) (int64, error)
}

type MessageExternalStore interface {
	Save(ctx context.Context, rec *model.MessageExternalID) error
	LookupMessageID(ctx context.Context, gateID, externalID string) (uuid.UUID, error)
	LookupExternalID(ctx context.Context, messageID uuid.UUID, gateID string) (string, error)
	UpdateDelivery(ctx context.Context, in *model.MessageDelivery) (*model.MessageExternalID, error)
}

type ThreadDialogStore interface {
	Create(ctx context.Context, threadDialog *model.ThreadDialogExtended) (*model.ThreadDialogExtended, error)
	Delete(ctx context.Context, memberID uuid.UUID, leaveReason *string) error
	AdoptUntrackedBot(ctx context.Context, threadID, newMemberID uuid.UUID) (uuid.UUID, error)
	GetQuickView(ctx context.Context, filter *model.ThreadDialogStoreFilter) ([]*model.ThreadDialog, error)
	GetFullView(ctx context.Context, filter *model.ThreadDialogStoreFilter) ([]*model.ThreadDialogExtended, error)
	FindActorsPair(ctx context.Context, initiatorsContact, targetMember uuid.UUID) (*model.ThreadDialogExtended, *model.ThreadDialogExtended, error)
}

type ThreadStore interface {
	Create(ctx context.Context, req *model.Thread) (*model.Thread, error)
	Get(ctx context.Context, query queryobject.QueryObject) (*model.Thread, error)
	Search(ctx context.Context, query queryobject.QueryObject) ([]*model.Thread, error)
	ResolveThread(ctx context.Context, q model.ResolveThreadQuery) (*model.Thread, error)
	SearchLeft(ctx context.Context, query queryobject.QueryObject) ([]*model.Thread, error)
	// LockForUpdate row-locks the thread; writers lock thread -> thread_dialog
	// in send order to prevent deadlock, and reads see all earlier commits.
	LockForUpdate(ctx context.Context, threadID uuid.UUID) error
	// SetCRMContact binds the CRM contact and records how it was chosen. An
	// empty id clears the contact but keeps the source, so an operator's
	// "no contact" is not replaced by identification.
	SetCRMContact(ctx context.Context, threadID uuid.UUID, crmContactID string, source model.CRMContactSource) error
	// GetCRMContactBinding returns the thread's CRM contact binding; NotFound
	// when the thread does not exist in the domain.
	GetCRMContactBinding(ctx context.Context, threadID uuid.UUID, domainID int) (model.CRMContactBinding, error)
	// Counters counts the member's active chats per folder, split by the snoozed tag.
	Counters(ctx context.Context, q model.ThreadCountersQuery) (model.ThreadCounters, error)
}

type ThreadPermissionStore interface {
	Create(ctx context.Context, in *model.ThreadPermission) (*model.ThreadPermission, error)
	Get(ctx context.Context, in *model.ThreadPermissionStoreFilters) ([]*model.ThreadPermission, error)
	Update(ctx context.Context, in *model.UpdateThreadPermissionRequest) (*model.ThreadPermission, error)
}

type MessageHistory interface {
	Search(ctx context.Context, query queryobject.QueryObject) ([]*model.Message, error)
}

type MessageRevisionStore interface {
	Search(ctx context.Context, messageID uuid.UUID, domainID int32, callerID uuid.UUID) ([]*model.MessageChangeEntry, error)
}

// FileAccessStore finds the newest non-deleted message carrying a stored file
// that the caller may read: a message of a thread where the caller is an
// active member or holds an active preview (absorbed threads included), or a
// message sent during a membership the caller has left. systemCall accepts
// any message of the domain.
type FileAccessStore interface {
	Find(ctx context.Context, fileID int64, domainID int32, callerID uuid.UUID, systemCall bool) (*model.FileAccess, error)
}

type DirectThreadDialogOrchestration interface {
	InitializeFullDirectThread(ctx context.Context, req *model.CreateDirectThreadDialogRequest) ([]*model.DirectThreadDialog, error)
}

type InteractiveCallback interface {
	Save(ctx context.Context, callback *model.InteractiveCallback) (*model.InteractiveCallback, error)
}

// MessageReactionStore persists emoji reactions. A member holds at most one
// reaction per message; SetReaction applies set/replace/remove toggle semantics
// idempotently and reports the resulting state.
type MessageReactionStore interface {
	SetReaction(ctx context.Context, reaction *model.Reaction) (*model.ReactionResult, error)
	// AggregateForMessage returns the per-emoji reaction aggregate for a message,
	// ordered by first-reaction time (the read-model the history view exposes).
	AggregateForMessage(ctx context.Context, messageID uuid.UUID) ([]*model.MessageReaction, error)
}

type ThreadVariablesStore interface {
	Set(ctx context.Context, variables *model.SetThreadVariablesCommand) (*model.ThreadVariables, error)
	Search(ctx context.Context, query model.GetThreadVariablesQuery) (model.Page[*model.ThreadVariables], error)
	Locate(ctx context.Context, query model.LocateThreadVariablesQuery) (*model.ThreadVariables, error)
	Flush(ctx context.Context, flushCmd model.FlushVariablesCommand) (*model.ThreadVariables, error)
}

type BotControlStore interface {
	// Push adds a new entry onto the stack and updates thread.bot_controller_id.
	// Returns the previous top entry.
	Push(ctx context.Context, transition model.BotControlTransition) (*model.BotControlPushResult, error)

	// Pop removes the stack entry for the given memberID (thread_dialog.id).
	// If the member was the current top (max position), updates bot_controller_id to the new top.
	// If the member is marked auto_leave, it is soft-deleted.
	// Returns the new top entry after removal (nil if stack is now empty and no owner bot).
	Pop(ctx context.Context, threadID, memberID uuid.UUID, reason model.BotControlReason, triggeredBy *uuid.UUID) (*model.BotControlStackEntry, error)

	// GetStack returns all entries for a thread ordered by position asc.
	GetStack(ctx context.Context, threadID uuid.UUID) ([]*model.BotControlStackEntry, error)

	// ClearController sets thread.bot_controller_id to NULL and returns the member id it pointed
	// to (nil if there was none). Used to release a controller that lingers without a matching
	// stack entry (legacy data, or the owner-bot fallback), so /close stays effective.
	ClearController(ctx context.Context, threadID uuid.UUID) (*uuid.UUID, error)

	// SetController points thread.bot_controller_id at an existing stack member without
	// pushing a new entry. Used to re-grant control to a bot that is already on the stack —
	// e.g. the owner bot that never leaves the stack but whose flow went idle and must be
	// restarted on the next customer message.
	SetController(ctx context.Context, threadID, memberID uuid.UUID) error

	// RestoreController grants control to the stack top or the owner bot if no bot holds it.
	// Returns the current controller (nil if the thread has no bot) and whether this call granted it.
	RestoreController(ctx context.Context, threadID uuid.UUID) (*model.BotControlStackEntry, bool, error)
}

type ThreadTagStore interface {
	// Add is idempotent: tagging a thread with a tag it already has returns the existing tag
	// with inserted=false.
	Add(ctx context.Context, tag *model.ThreadTag) (result *model.ThreadTag, inserted bool, err error)

	// Remove is scoped by contactID as well as tagID, so a contact can only delete their own tags.
	// It returns the thread the tag was on.
	Remove(ctx context.Context, tagID, contactID uuid.UUID) (uuid.UUID, error)

	// RemoveByName deletes the contact's tag on the thread and reports whether it existed.
	RemoveByName(ctx context.Context, threadID, contactID uuid.UUID, tag string) (bool, error)

	// RemoveForContacts deletes the contacts' tags on the thread (only the given tags when tags
	// is non-empty) and returns the contacts that lost at least one tag.
	RemoveForContacts(ctx context.Context, threadID uuid.UUID, contactIDs []uuid.UUID, tags []string) ([]uuid.UUID, error)

	// ListNames returns the contact's tags on the thread, oldest first.
	ListNames(ctx context.Context, threadID, contactID uuid.UUID) ([]string, error)

	ListForContact(ctx context.Context, contactID uuid.UUID, threadIDs []uuid.UUID) (map[uuid.UUID][]*model.ThreadTag, error)

	// SearchTags returns the contactID's distinct tag strings, ordered alphabetically,
	// fetching up to size+1 rows so callers can derive a next-page flag (same convention
	// as the rest of this service's offset pagination).
	SearchTags(ctx context.Context, contactID uuid.UUID, page, size int) ([]string, error)
}

type ThreadPreviewStore interface {
	// GetActiveForUpdate row-locks (FOR UPDATE) and returns the active preview of contactID
	// in threadID; domainID > 0 also matches the domain. ErrPreviewNotActive when none.
	GetActiveForUpdate(ctx context.Context, threadID, contactID uuid.UUID, domainID int) (*model.ThreadPreview, error)
	// Upsert grants a preview expiring ttl from the DB's now(): it closes a lapsed unrevoked row
	// as 'expired', then inserts a new row or, when an active one exists, moves its expires_at.
	// Must run inside a transaction. FK violation → NotFound.
	Upsert(ctx context.Context, preview *model.ThreadPreview, ttl time.Duration) (*model.ThreadPreview, error)
	// Revoke stamps revoked_at = now() and the reason; ErrPreviewNotActive if already revoked.
	Revoke(ctx context.Context, previewID uuid.UUID, reason model.PreviewRevokeReason) error
	// CanRead reports whether callerID is an active member of threadID or owns an active
	// preview of it; domainID > 0 also requires that domain.
	CanRead(ctx context.Context, threadID, callerID uuid.UUID, domainID int) (bool, error)
}

// ReferenceStore keeps the local display directories (source_ref, queue_ref)
// refreshed on write. Upserts are idempotent and touch updated_at only on change.
type ReferenceStore interface {
	UpsertSource(ctx context.Context, ref *model.SourceRef) error
	UpsertQueue(ctx context.Context, ref *model.QueueRef) error
}

// ConversationStore: Open and Close expect the caller to hold the thread row lock
// (LockThread or ThreadStore.LockForUpdate).
type ConversationStore interface {
	// Open: a zero conv.ID is generated by the database.
	Open(ctx context.Context, conv *model.Conversation) (*model.Conversation, error)
	FindOpen(ctx context.Context, threadID uuid.UUID, domainID int) (*model.Conversation, error)
	Get(ctx context.Context, id uuid.UUID, domainID int) (*model.Conversation, error)
	// LockThread locks the thread row in ThreadStore.LockForUpdate's order; NotFound outside domainID.
	LockThread(ctx context.Context, threadID uuid.UUID, domainID int, senderID uuid.UUID) (*model.ConversationThread, error)
	// Close returns ErrConversationNotFound when already closed or not in the domain.
	Close(ctx context.Context, id uuid.UUID, domainID int, reason model.ConversationCloseReason) (*model.Conversation, error)
	// List returns the thread's conversations, newest first.
	List(ctx context.Context, threadID uuid.UUID, domainID, offset, limit int) ([]*model.Conversation, error)

	BeginConversation(ctx context.Context, threadID, memberID, startMessageID uuid.UUID, domainID int64) (uuid.UUID, error)

	ReportFlowLost(ctx context.Context, threadID, memberID, conversationID string) (*model.Conversation, error)
	BatchReportFlowLost(ctx context.Context, batch []*model.ConversationFlowLost) ([]*model.Conversation, error)

	// MarkFlowEnded records that the owner flow ended while someone held the conversation.
	MarkFlowEnded(ctx context.Context, id uuid.UUID, domainID int) error
	// ClearFlowEnded: an owner flow may run in the open conversation again.
	ClearFlowEnded(ctx context.Context, threadID uuid.UUID, domainID int) error
}

// ContactCandidateStore keeps the CRM contacts identified for a thread.
type ContactCandidateStore interface {
	// List returns the thread's candidates, verified first.
	List(ctx context.Context, threadID uuid.UUID, domainID int) (model.ContactCandidates, error)
	// Upsert stores new candidates and replaces the trust and reasons of known ones.
	Upsert(ctx context.Context, candidates model.ContactCandidates) error
	// SaveDuplicate records a set of verified candidates once.
	SaveDuplicate(ctx context.Context, dup *model.ContactDuplicate) error
	// ChannelCheckedAt returns when the CRM was observed by the newest stored
	// search of the thread's channel identifiers; checked is false when they
	// were never searched.
	ChannelCheckedAt(ctx context.Context, threadID uuid.UUID) (at time.Time, checked bool, err error)
	// MarkChannelChecked records a search of the channel identifiers that
	// observed the CRM at observedAt; an older observation never replaces a
	// newer one.
	MarkChannelChecked(ctx context.Context, threadID uuid.UUID, domainID int, observedAt time.Time) error
}

// ThreadMergeStore keeps the bookkeeping of contact merges
// (ThreadManagement.MergeContactThreads) and copies membership and thread
// state from the merged side onto the surviving one. Writes expect the caller
// to hold the row locks of the threads involved (ThreadStore.LockForUpdate).
type ThreadMergeStore interface {
	// ListSources returns the source contact's owner, non-bot memberships in
	// domainID: the live ones and the ones an earlier merge already handed over
	// to targetContactID (left with leave reason identity_linked while the
	// target is an active member), ordered by thread id.
	ListSources(ctx context.Context, domainID int, sourceContactID, targetContactID uuid.UUID) ([]*model.ThreadMergeSource, error)
	// FindDialog returns the contact's active membership of the thread with
	// permissions, settings, channel (via) and queue; nil when there is none.
	FindDialog(ctx context.Context, threadID, contactID uuid.UUID) (*model.ThreadDialogExtended, error)
	// ListAbsorbable returns the target contact's live direct threads (owner,
	// non-bot membership) with the bot contact as an active member, other than
	// survivorThreadID and not absorbed already, ordered by id.
	ListAbsorbable(ctx context.Context, domainID int, survivorThreadID, targetContactID, botContactID uuid.UUID) ([]uuid.UUID, error)
	// CopyMemberState copies the read/delivered horizons, the unread counter and
	// the direct settings of one membership onto another.
	CopyMemberState(ctx context.Context, fromDialogID, toDialogID uuid.UUID) error
	// CopyTags adds the tags fromContactID has on fromThreadID to toContactID on
	// toThreadID; tags the target already has are kept once.
	CopyTags(ctx context.Context, fromThreadID, fromContactID, toThreadID, toContactID uuid.UUID) error
	// MergeThreadData moves what the absorbed thread knows into the survivor
	// without overriding it: thread-level variables only for keys the survivor
	// lacks, the variables of the conversation closed by the merge onto the
	// survivor's open conversation (skipped when it has none), the CRM contact
	// only when the survivor has no binding, and the union of the CRM contact
	// candidates.
	MergeThreadData(ctx context.Context, absorbedThreadID, survivorThreadID uuid.UUID) error
	// Record stores the merge; a thread already absorbed is left as it is.
	Record(ctx context.Context, merge *model.ThreadMerge) error
	// ListAbsorbed returns the threads absorbed into survivorThreadID for
	// targetContactID, oldest first.
	ListAbsorbed(ctx context.Context, survivorThreadID, targetContactID uuid.UUID) ([]uuid.UUID, error)
}
