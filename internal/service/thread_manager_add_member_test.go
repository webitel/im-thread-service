package service

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/event"
	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/domain/shared"
	"github.com/webitel/im-thread-service/internal/service/dto"
	"github.com/webitel/im-thread-service/internal/store"
	queryobject "github.com/webitel/im-thread-service/internal/store/query_object"
)

type fakeUnitOfWork struct {
	threadDialogStore    store.ThreadDialogStore
	messageStore         store.MessageStore
	messageExternalStore store.MessageExternalStore
	messageStatusStore   store.MessageStatusStore
	messageReactionStore store.MessageReactionStore
	outboxStore          store.OutboxStore
	botControlStore      store.BotControlStore
	threadStore          store.ThreadStore
	threadTagStore       store.ThreadTagStore
	threadVariablesStore store.ThreadVariablesStore
	threadPreviewStore   store.ThreadPreviewStore
	referenceStore       store.ReferenceStore
	candidateStore       store.ContactCandidateStore
	conversationStore    store.ConversationStore
}

func (f fakeUnitOfWork) WithinTransaction(ctx context.Context, fn func(context.Context, store.UnitOfWork) error) error {
	return fn(ctx, f)
}

func (f fakeUnitOfWork) ThreadDialogStore() store.ThreadDialogStore {
	return f.threadDialogStore
}

func (f fakeUnitOfWork) ThreadStore() store.ThreadStore {
	// Mutations row-lock the thread first; tests that do not care get a no-op.
	if f.threadStore == nil {
		return &fakeThreadStore{}
	}

	return f.threadStore
}

func (f fakeUnitOfWork) ThreadPermissionStore() store.ThreadPermissionStore {
	return nil
}

func (f fakeUnitOfWork) MessageHistory() store.MessageHistory {
	return nil
}

func (f fakeUnitOfWork) MessageRevisions() store.MessageRevisionStore {
	return nil
}

func (f fakeUnitOfWork) Messages() store.MessageStore {
	return f.messageStore
}

func (f fakeUnitOfWork) MessageExternal() store.MessageExternalStore {
	return f.messageExternalStore
}

func (f fakeUnitOfWork) MessageStatuses() store.MessageStatusStore {
	if f.messageStatusStore == nil {
		return noopMessageStatusStore{}
	}

	return f.messageStatusStore
}

type noopMessageStatusStore struct{}

func (noopMessageStatusStore) InsertSent(context.Context, *model.Message, []uuid.UUID) error {
	return nil
}

func (noopMessageStatusStore) MarkDelivered(context.Context, []*model.StatusReceipt) ([]*model.StatusChange, error) {
	return nil, nil
}

func (noopMessageStatusStore) MarkRead(context.Context, []*model.ReadReceipt) ([]*model.StatusChange, error) {
	return nil, nil
}

func (noopMessageStatusStore) MarkFailed(context.Context, []*model.StatusReceipt) ([]*model.StatusChange, error) {
	return nil, nil
}

func (noopMessageStatusStore) MarkUnreportedFailed(context.Context, []*model.StatusReceipt) ([]*model.StatusChange, error) {
	return nil, nil
}

func (noopMessageStatusStore) ReadUnread(context.Context, int32, uuid.UUID, []uuid.UUID) (map[uuid.UUID]int64, error) {
	return make(map[uuid.UUID]int64), nil
}

func (noopMessageStatusStore) ReadMemberStates(context.Context, int32, uuid.UUID, []uuid.UUID) (map[uuid.UUID][]model.MemberReadState, error) {
	return make(map[uuid.UUID][]model.MemberReadState), nil
}

func (noopMessageStatusStore) UnreadSummary(context.Context, int32, uuid.UUID) (model.UnreadSummary, error) {
	return model.UnreadSummary{}, nil
}

func (noopMessageStatusStore) ReconcileUnread(context.Context, int32) (int64, error) {
	return 0, nil
}

func (noopMessageStatusStore) RecountUnread(context.Context, []uuid.UUID) error {
	return nil
}

func (f fakeUnitOfWork) Outbox() store.OutboxStore {
	return f.outboxStore
}

func (f fakeUnitOfWork) InteractiveCallback() store.InteractiveCallback {
	return nil
}

func (f fakeUnitOfWork) MessageReactions() store.MessageReactionStore {
	return f.messageReactionStore
}

func (f fakeUnitOfWork) BotControl() store.BotControlStore {
	if f.botControlStore == nil {
		return &fakeBotControlStore{}
	}

	return f.botControlStore
}

func (f fakeUnitOfWork) ThreadTagStore() store.ThreadTagStore {
	if f.threadTagStore == nil {
		return noopThreadTagStore{}
	}

	return f.threadTagStore
}

func (f fakeUnitOfWork) ThreadVariables() store.ThreadVariablesStore {
	if f.threadVariablesStore == nil {
		return noopThreadVariablesStore{}
	}

	return f.threadVariablesStore
}

func (f fakeUnitOfWork) ThreadPreviews() store.ThreadPreviewStore {
	if f.threadPreviewStore == nil {
		return &fakeThreadPreviewStore{}
	}

	return f.threadPreviewStore
}

func (f fakeUnitOfWork) ContactCandidates() store.ContactCandidateStore {
	if f.candidateStore == nil {
		return &fakeContactCandidateStore{}
	}

	return f.candidateStore
}

// Conversations defaults to a stateless store of threads without
// conversations; the stateful fake keeps state across calls of one test, so
// tests that use conversations inject newFakeConversationStore().
func (f fakeUnitOfWork) Conversations() store.ConversationStore {
	if f.conversationStore == nil {
		return noConversationStore{}
	}

	return f.conversationStore
}

func (f fakeUnitOfWork) References() store.ReferenceStore {
	if f.referenceStore == nil {
		return &fakeReferenceStore{}
	}

	return f.referenceStore
}

// fakeReferenceStore records every upsert so tests can assert on the write path.
type fakeReferenceStore struct {
	sources []*model.SourceRef
	queues  []*model.QueueRef
	err     error
}

func (f *fakeReferenceStore) UpsertSource(_ context.Context, ref *model.SourceRef) error {
	if f.err != nil {
		return f.err
	}

	f.sources = append(f.sources, ref)

	return nil
}

func (f *fakeReferenceStore) UpsertQueue(_ context.Context, ref *model.QueueRef) error {
	if f.err != nil {
		return f.err
	}

	f.queues = append(f.queues, ref)

	return nil
}

type noopThreadVariablesStore struct{}

func (noopThreadVariablesStore) Set(ctx context.Context, variables *model.SetThreadVariablesCommand) (*model.ThreadVariables, error) {
	return variables.Variables, nil
}

func (noopThreadVariablesStore) Search(ctx context.Context, query model.GetThreadVariablesQuery) (model.Page[*model.ThreadVariables], error) {
	return model.Page[*model.ThreadVariables]{}, nil
}

func (noopThreadVariablesStore) Locate(ctx context.Context, query model.LocateThreadVariablesQuery) (*model.ThreadVariables, error) {
	return nil, nil //nolint:nilnil // matches the store contract: a thread with no variables is (nil, nil)
}

func (noopThreadVariablesStore) Flush(ctx context.Context, flushCmd model.FlushVariablesCommand) (*model.ThreadVariables, error) {
	return nil, nil //nolint:nilnil // same contract: nothing flushed is (nil, nil)
}

type fakeTagHooks struct {
	messages []*model.Message
	left     []uuid.UUID
}

func (f *fakeTagHooks) OnMessage(_ context.Context, _ store.UnitOfWork, msg *model.Message) error {
	f.messages = append(f.messages, msg)

	return nil
}

func (f *fakeTagHooks) OnMemberLeft(_ context.Context, _ store.UnitOfWork, _, contactID uuid.UUID) error {
	f.left = append(f.left, contactID)

	return nil
}

type noopThreadTagStore struct{}

func (noopThreadTagStore) Add(ctx context.Context, tag *model.ThreadTag) (*model.ThreadTag, bool, error) {
	return tag, true, nil
}

func (noopThreadTagStore) Remove(context.Context, uuid.UUID, uuid.UUID) (uuid.UUID, error) {
	return uuid.Nil, nil
}

func (noopThreadTagStore) RemoveByName(context.Context, uuid.UUID, uuid.UUID, string) (bool, error) {
	return false, nil
}

func (noopThreadTagStore) RemoveForContacts(context.Context, uuid.UUID, []uuid.UUID, []string) ([]uuid.UUID, error) {
	return nil, nil
}

func (noopThreadTagStore) ListNames(context.Context, uuid.UUID, uuid.UUID) ([]string, error) {
	return nil, nil
}

func (noopThreadTagStore) ListForContact(context.Context, uuid.UUID, []uuid.UUID) (map[uuid.UUID][]*model.ThreadTag, error) {
	return make(map[uuid.UUID][]*model.ThreadTag), nil
}

func (noopThreadTagStore) SearchTags(context.Context, uuid.UUID, int, int) ([]string, error) {
	return nil, nil
}

type fakeThreadPreviewStore struct {
	active        *model.ThreadPreview
	canRead       bool
	created       *model.ThreadPreview
	createdTTL    time.Duration
	extendedID    uuid.UUID
	extendedTTL   time.Duration
	revokedID     uuid.UUID
	revokedReason model.PreviewRevokeReason
	getErr        error
}

func (f *fakeThreadPreviewStore) GetActiveForUpdate(ctx context.Context, threadID, contactID uuid.UUID, domainID int) (*model.ThreadPreview, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}

	if f.active == nil {
		return nil, store.ErrPreviewNotActive
	}

	return f.active, nil
}

// Upsert mirrors the SQL: extends f.active when set, otherwise records a new preview.
func (f *fakeThreadPreviewStore) Upsert(ctx context.Context, preview *model.ThreadPreview, ttl time.Duration) (*model.ThreadPreview, error) {
	if f.active != nil {
		f.extendedID = f.active.ID
		f.extendedTTL = ttl
		f.active.ExpiresAt = time.Now().Add(ttl)

		return f.active, nil
	}

	f.created = preview
	f.createdTTL = ttl

	if preview.ID == uuid.Nil {
		preview.ID = uuid.New()
	}

	preview.ExpiresAt = time.Now().Add(ttl)

	return preview, nil
}

func (f *fakeThreadPreviewStore) Revoke(ctx context.Context, previewID uuid.UUID, reason model.PreviewRevokeReason) error {
	f.revokedID = previewID

	f.revokedReason = reason
	if f.active == nil || f.active.ID != previewID {
		return store.ErrPreviewNotActive
	}

	revoked := time.Now()
	f.active.RevokedAt = &revoked
	f.active.RevokeReason = &reason

	return nil
}

func (f *fakeThreadPreviewStore) CanRead(ctx context.Context, threadID, callerID uuid.UUID, domainID int) (bool, error) {
	return f.canRead, nil
}

type fakeThreadDialogStore struct {
	fullViewResult  []*model.ThreadDialogExtended
	lastFilter      *model.ThreadDialogStoreFilter
	initiatorPair   *model.ThreadDialogExtended
	targetPair      *model.ThreadDialogExtended
	lastDeleteID    uuid.UUID
	lastReason      *string
	lastCreate      *model.ThreadDialogExtended
	quickViewResult []*model.ThreadDialog
	quickViewCalls  int
	adoptResult     uuid.UUID
	adoptCalls      int
	adoptNewMember  uuid.UUID
}

func (f *fakeThreadDialogStore) AdoptUntrackedBot(ctx context.Context, threadID, newMemberID uuid.UUID) (uuid.UUID, error) {
	f.adoptCalls++
	f.adoptNewMember = newMemberID

	return f.adoptResult, nil
}

func (f *fakeThreadDialogStore) Create(ctx context.Context, threadDialog *model.ThreadDialogExtended) (*model.ThreadDialogExtended, error) {
	f.lastCreate = threadDialog
	if threadDialog == nil {
		return nil, errors.InvalidArgument("received nil pointer thread dialog")
	}

	if threadDialog.ID == uuid.Nil {
		threadDialog.ID = uuid.New()
	}

	return threadDialog, nil
}

func (f *fakeThreadDialogStore) Delete(ctx context.Context, memberID uuid.UUID, leaveReason *string) error {
	f.lastDeleteID = memberID
	f.lastReason = leaveReason

	return nil
}

func (f *fakeThreadDialogStore) GetQuickView(ctx context.Context, filter *model.ThreadDialogStoreFilter) ([]*model.ThreadDialog, error) {
	f.lastFilter = filter
	f.quickViewCalls++

	return f.quickViewResult, nil
}

func (f *fakeThreadDialogStore) GetFullView(ctx context.Context, filter *model.ThreadDialogStoreFilter) ([]*model.ThreadDialogExtended, error) {
	f.lastFilter = filter

	return f.fullViewResult, nil
}

func (f *fakeThreadDialogStore) FindActorsPair(ctx context.Context, initiatorsContact, targetMember uuid.UUID) (*model.ThreadDialogExtended, *model.ThreadDialogExtended, error) {
	return f.initiatorPair, f.targetPair, nil
}

type publishedOutboxEvent struct {
	topic string
	event event.Outboxer
}

var _ store.ThreadStore = (*fakeThreadStore)(nil)

type fakeThreadStore struct {
	onLock func(*fakeThreadStore)
	// onBindingRead runs before the n-th (1-based) binding read.
	onBindingRead func(f *fakeThreadStore, n int)
	bindingReads  int

	getResult       *model.Thread
	getError        error
	searchResult    []*model.Thread
	lastQueryObject queryobject.QueryObject

	setCRMContactErr     error
	setCRMContactCalls   []string
	setCRMContactSources []model.CRMContactSource
	binding              model.CRMContactBinding
	bindingErr           error

	counters      model.ThreadCounters
	countersErr   error
	countersQuery model.ThreadCountersQuery
}

func (f *fakeThreadStore) ResolveThread(ctx context.Context, q model.ResolveThreadQuery) (*model.Thread, error) {
	panic("unimplemented")
}

func (f *fakeThreadStore) Search(_ context.Context, query queryobject.QueryObject) ([]*model.Thread, error) {
	f.lastQueryObject = query

	return f.searchResult, nil
}

func (f *fakeThreadStore) LockForUpdate(context.Context, uuid.UUID) error {
	// onLock simulates a writer that held the row lock first (an operator).
	if f.onLock != nil {
		f.onLock(f)
	}

	return nil
}

func (f *fakeThreadStore) Counters(_ context.Context, q model.ThreadCountersQuery) (model.ThreadCounters, error) {
	f.countersQuery = q

	if f.countersErr != nil {
		return model.ThreadCounters{}, f.countersErr
	}

	return f.counters, nil
}

func (f *fakeThreadStore) SetCRMContact(_ context.Context, _ uuid.UUID, crmContactID string, source model.CRMContactSource) error {
	f.setCRMContactCalls = append(f.setCRMContactCalls, crmContactID)
	f.setCRMContactSources = append(f.setCRMContactSources, source)

	if f.setCRMContactErr == nil {
		f.binding = model.CRMContactBinding{CRMContactID: crmContactID, Source: source}
	}

	return f.setCRMContactErr
}

func (f *fakeThreadStore) GetCRMContactBinding(context.Context, uuid.UUID, int) (model.CRMContactBinding, error) {
	f.bindingReads++
	if f.onBindingRead != nil {
		f.onBindingRead(f, f.bindingReads)
	}

	return f.binding, f.bindingErr
}

func (f *fakeThreadStore) SearchLeft(ctx context.Context, query queryobject.QueryObject) ([]*model.Thread, error) {
	panic("unimplemented")
}

func (f *fakeThreadStore) Get(ctx context.Context, qo queryobject.QueryObject) (*model.Thread, error) {
	f.lastQueryObject = qo
	if f.getError != nil {
		return nil, f.getError
	}

	return f.getResult, nil
}

func (f *fakeThreadStore) Create(ctx context.Context, thread *model.Thread) (*model.Thread, error) {
	return nil, errors.Unavailable("method unimplemented")
}

func (f *fakeThreadStore) Update(ctx context.Context, thread *model.Thread) error {
	return nil
}

type fakeOutboxStore struct {
	published []publishedOutboxEvent
}

func (f *fakeOutboxStore) Publish(ctx context.Context, topic string, event event.Outboxer) error {
	f.published = append(f.published, publishedOutboxEvent{topic: topic, event: event})

	return nil
}

func (f *fakeOutboxStore) Cleanup(ctx context.Context, opt *model.OutboxCleanupOptions) (int64, error) {
	return 0, nil
}

type fakeMessageStore struct {
	lastSavedSystemMessage *model.Message
	replyPreview           *model.ReplyToPreview
	replyPreviewErr        error

	editMessageErr    error
	editMessageCalls  int
	lastEditedMessage *model.Message

	deleteMessagesResult *model.MessageDeleteResult
	deleteMessagesErr    error
	deleteMessagesCalls  int
	lastDeletedIDs       []uuid.UUID
	lastDeleterID        uuid.UUID

	replaceFailedErr     error
	replaceFailedCalls   int
	lastReplacedOriginal uuid.UUID
	lastReplacement      uuid.UUID
	lastReplaceThread    uuid.UUID
	lastReplaceActor     uuid.UUID

	retryTargets     map[uuid.UUID]*model.RetryTarget
	retryTargetCalls int
	replaceHook      func()

	forwardSources    []*model.Message
	forwardSkipped    []model.MessageSkip
	forwardSourcesErr error
	lastForwardIDs    []uuid.UUID
	lastForwardCaller uuid.UUID

	copyAttachmentsErr   error
	copiedAttachmentsFor []uuid.UUID
	savedMessages        []*model.Message
}

func (f *fakeMessageStore) SaveMessage(ctx context.Context, msg *model.Message) (*model.Message, error) {
	if msg.ID == uuid.Nil {
		msg.ID = uuid.Must(uuid.NewV7())
	}

	f.savedMessages = append(f.savedMessages, msg)

	return msg, nil
}

func (f *fakeMessageStore) LoadForwardSources(
	ctx context.Context,
	ids []uuid.UUID,
	callerID uuid.UUID,
	domainID int32,
) (*model.MessageForwardSources, error) {
	f.lastForwardIDs = ids
	f.lastForwardCaller = callerID

	if f.forwardSourcesErr != nil {
		return nil, f.forwardSourcesErr
	}

	return &model.MessageForwardSources{
		Sources: f.forwardSources,
		Skipped: f.forwardSkipped,
	}, nil
}

func (f *fakeMessageStore) CopyAttachments(ctx context.Context, sourceID, targetID uuid.UUID) error {
	if f.copyAttachmentsErr != nil {
		return f.copyAttachmentsErr
	}

	f.copiedAttachmentsFor = append(f.copiedAttachmentsFor, sourceID)

	return nil
}

func (f *fakeMessageStore) GetReplyPreview(ctx context.Context, id uuid.UUID, domainID int32) (*model.ReplyToPreview, error) {
	if f.replyPreviewErr != nil {
		return nil, f.replyPreviewErr
	}

	if f.replyPreview == nil {
		return nil, store.ErrReplyTargetNotFound
	}

	return f.replyPreview, nil
}

func (f *fakeMessageStore) SaveImages(ctx context.Context, messageID uuid.UUID, images []*model.MessageImage) ([]*model.MessageImage, error) {
	return images, nil
}

func (f *fakeMessageStore) SaveDocuments(ctx context.Context, messageID uuid.UUID, docs []*model.MessageDocument) ([]*model.MessageDocument, error) {
	return docs, nil
}

func (f *fakeMessageStore) FileIDsBoundToOtherThreads(ctx context.Context, fileIDs []int64, threadID uuid.UUID) ([]int64, error) {
	return nil, nil
}

func (f *fakeMessageStore) ReadMessage(ctx context.Context, read struct {
	DomainID  int32
	ThreadID  uuid.UUID
	MessageID uuid.UUID
	UserID    uuid.UUID
},
) error {
	return nil
}

func (f *fakeMessageStore) SaveMessageContact(ctx context.Context, msg *model.Message) (*model.Message, error) {
	return msg, nil
}

func (f *fakeMessageStore) SaveMessageLocation(ctx context.Context, msg *model.Message) (*model.Message, error) {
	return msg, nil
}

func (f *fakeMessageStore) SaveInteractiveMessage(ctx context.Context, msg *model.Message) (*model.Message, error) {
	return msg, nil
}

func (f *fakeMessageStore) EditMessage(ctx context.Context, msg *model.Message) (*model.Message, error) {
	f.editMessageCalls++
	f.lastEditedMessage = msg

	if f.editMessageErr != nil {
		return nil, f.editMessageErr
	}

	return msg, nil
}

func (f *fakeMessageStore) DeleteMessages(ctx context.Context, ids []uuid.UUID, deleterID uuid.UUID) (*model.MessageDeleteResult, error) {
	f.deleteMessagesCalls++
	f.lastDeletedIDs = ids
	f.lastDeleterID = deleterID

	if f.deleteMessagesErr != nil {
		return nil, f.deleteMessagesErr
	}

	return f.deleteMessagesResult, nil
}

func (f *fakeMessageStore) ReplaceFailedMessage(_ context.Context, originalID, replacementID, threadID, actorID uuid.UUID) (*model.Message, error) {
	f.replaceFailedCalls++
	f.lastReplacedOriginal = originalID
	f.lastReplacement = replacementID
	f.lastReplaceThread = threadID
	f.lastReplaceActor = actorID

	if f.replaceHook != nil {
		f.replaceHook()
	}

	if f.replaceFailedErr != nil {
		return nil, f.replaceFailedErr
	}

	now := time.Now().UTC()
	replaced := &model.Message{ID: originalID, ThreadID: threadID, SenderID: actorID, Type: model.MessageTypeText, DeletedAt: &now}

	if target := f.retryTargets[originalID]; target != nil {
		replaced.ConversationID = target.ConversationID
	}

	return replaced, nil
}

func (f *fakeMessageStore) GetRetryTarget(_ context.Context, id uuid.UUID, _ int32) (*model.RetryTarget, error) {
	f.retryTargetCalls++

	return f.retryTargets[id], nil
}

func (f *fakeMessageStore) SaveSystemMessage(ctx context.Context, msg *model.Message) (*model.Message, error) {
	f.lastSavedSystemMessage = msg
	if msg.ID == uuid.Nil {
		msg.ID = uuid.New()
	}

	now := time.Now().UTC()
	if msg.CreatedAt.IsZero() {
		msg.CreatedAt = now
	}

	if msg.UpdatedAt.IsZero() {
		msg.UpdatedAt = now
	}

	return msg, nil
}

type fakePrivacyChecker struct{}

func (f fakePrivacyChecker) CanInvite(ctx context.Context, initiatorID, targetID uuid.UUID) error {
	return nil
}

func (f fakePrivacyChecker) CanSend(ctx context.Context, senderID, recipientID uuid.UUID) error {
	return nil
}

func TestFindAddMemberActors_ResolvesInitiatorAndTargetByContactID(t *testing.T) {
	threadID := uuid.New()
	initiatorContactID := uuid.New()
	targetContactID := uuid.New()
	threadDialogStore := &fakeThreadDialogStore{
		fullViewResult: []*model.ThreadDialogExtended{
			{ContactID: initiatorContactID, ThreadID: threadID},
			{ContactID: targetContactID, ThreadID: threadID},
		},
	}
	svc := &ThreadManagementService{
		tagHooks: &fakeTagHooks{},
		uow:      fakeUnitOfWork{threadDialogStore: threadDialogStore},
	}

	initiator, target, err := svc.findAddMemberActors(context.Background(), threadID, initiatorContactID, targetContactID)

	require.NoError(t, err)
	require.NotNil(t, initiator)
	require.NotNil(t, target)
	require.Equal(t, initiatorContactID, initiator.ContactID)
	require.Equal(t, targetContactID, target.ContactID)
	require.NotNil(t, threadDialogStore.lastFilter)
	require.Equal(t, []uuid.UUID{threadID}, threadDialogStore.lastFilter.ThreadIDs)
	require.Equal(t, []uuid.UUID{initiatorContactID, targetContactID}, threadDialogStore.lastFilter.ContactIDs)
}

func TestRemoveMember_ForwardsLeaveReasonToStoreDelete(t *testing.T) {
	targetID := uuid.New()
	threadID := uuid.New()
	reason := "left by own decision"

	threadDialogStore := &fakeThreadDialogStore{
		targetPair: &model.ThreadDialogExtended{
			BaseModel: shared.BaseModel{ID: targetID, DomainID: 1},
			ThreadID:  threadID,
			ContactID: uuid.New(),
		},
		quickViewResult: []*model.ThreadDialog{
			{BaseModel: shared.BaseModel{ID: targetID}, ContactID: uuid.New(), ThreadID: threadID, ThreadRole: model.RoleMember},
		},
	}
	messageStore := &fakeMessageStore{}
	outboxStore := &fakeOutboxStore{}

	svc := &ThreadManagementService{
		tagHooks: &fakeTagHooks{},
		uow:      fakeUnitOfWork{threadDialogStore: threadDialogStore, messageStore: messageStore, outboxStore: outboxStore},
	}

	err := svc.RemoveMember(context.Background(), &dto.RemoveMemberRequest{
		TargetMemberID:     targetID,
		InitiatorContactID: uuid.Nil,
		Reason:             &reason,
	})

	require.NoError(t, err)
	require.Equal(t, targetID, threadDialogStore.lastDeleteID)
	require.NotNil(t, threadDialogStore.lastReason)
	require.Equal(t, reason, *threadDialogStore.lastReason)
}

func TestRemoveMember_SendsSystemMessageAndRetainsRemovedRecipient(t *testing.T) {
	initiatorMemberID := uuid.New()
	initiatorContactID := uuid.New()
	targetID := uuid.New()
	targetContactID := uuid.New()
	otherContactID := uuid.New()
	threadID := uuid.New()
	reason := "left by own decision"

	threadDialogStore := &fakeThreadDialogStore{
		initiatorPair: &model.ThreadDialogExtended{
			BaseModel:  shared.BaseModel{ID: initiatorMemberID, DomainID: 1},
			ContactID:  initiatorContactID,
			ThreadID:   threadID,
			ThreadRole: model.RoleOwner,
			Permissions: model.ThreadPermissions{
				CanAddMembers:    true,
				CanRemoveMembers: true,
			},
		},
		targetPair: &model.ThreadDialogExtended{
			BaseModel:  shared.BaseModel{ID: targetID, DomainID: 1},
			ContactID:  targetContactID,
			ThreadID:   threadID,
			ThreadRole: model.RoleMember,
		},
		quickViewResult: []*model.ThreadDialog{
			{BaseModel: shared.BaseModel{ID: initiatorMemberID}, ContactID: initiatorContactID, ThreadID: threadID, ThreadRole: model.RoleOwner},
			{BaseModel: shared.BaseModel{ID: targetID}, ContactID: targetContactID, ThreadID: threadID, ThreadRole: model.RoleMember},
			{BaseModel: shared.BaseModel{ID: uuid.New()}, ContactID: otherContactID, ThreadID: threadID, ThreadRole: model.RoleMember},
		},
	}
	messageStore := &fakeMessageStore{}
	outboxStore := &fakeOutboxStore{}
	tagHooks := &fakeTagHooks{}

	svc := &ThreadManagementService{
		tagHooks: tagHooks,
		uow: fakeUnitOfWork{
			threadDialogStore: threadDialogStore,
			messageStore:      messageStore,
			outboxStore:       outboxStore,
		},
	}

	err := svc.RemoveMember(context.Background(), &dto.RemoveMemberRequest{
		TargetMemberID:     targetID,
		InitiatorContactID: initiatorContactID,
		Reason:             &reason,
	})

	require.NoError(t, err)
	require.Equal(t, targetID, threadDialogStore.lastDeleteID)
	require.NotNil(t, messageStore.lastSavedSystemMessage)
	require.Equal(t, threadID, messageStore.lastSavedSystemMessage.ThreadID)
	require.Equal(t, model.MessageTypeSystem, messageStore.lastSavedSystemMessage.Type)
	require.NotNil(t, messageStore.lastSavedSystemMessage.System)
	require.Equal(t, memberRemovedSystemMessageType, messageStore.lastSavedSystemMessage.System.Type)
	require.Equal(t, targetID, messageStore.lastSavedSystemMessage.System.Metadata["removed_member_id"])
	require.Equal(t, targetContactID, messageStore.lastSavedSystemMessage.System.Metadata["removed_member_contact_id"])
	require.Equal(t, threadID, messageStore.lastSavedSystemMessage.System.Metadata["thread_id"])
	require.Equal(t, reason, messageStore.lastSavedSystemMessage.System.Metadata["reason"])
	require.Len(t, messageStore.lastSavedSystemMessage.To, 3)
	require.Equal(t, targetContactID, messageStore.lastSavedSystemMessage.To[1].ContactID)
	require.NotNil(t, messageStore.lastSavedSystemMessage.Member)
	require.Equal(t, initiatorMemberID, messageStore.lastSavedSystemMessage.Member.ID)
	require.GreaterOrEqual(t, len(outboxStore.published), 1)
	require.NotNil(t, threadDialogStore.lastFilter)
	require.Equal(t, []uuid.UUID{threadID}, threadDialogStore.lastFilter.ThreadIDs)
	require.Equal(t, []uuid.UUID{targetContactID}, tagHooks.left, "the removed member's tags are dropped")
	require.Len(t, tagHooks.messages, 1, "the member_removed system message runs the tag hooks")
	require.Equal(t, model.MessageTypeSystem, tagHooks.messages[0].Type)
}

func TestAddMember_SetsInvitedByFromInitiatorDialogID(t *testing.T) {
	threadID := uuid.New()
	initiatorContactID := uuid.New()
	newMemberContactID := uuid.New()
	initiatorMemberID := uuid.New()

	threadDialogStore := &fakeThreadDialogStore{
		fullViewResult: []*model.ThreadDialogExtended{
			{
				BaseModel:  shared.BaseModel{ID: initiatorMemberID, DomainID: 1},
				ContactID:  initiatorContactID,
				ThreadID:   threadID,
				ThreadRole: model.RoleOwner,
				Permissions: model.ThreadPermissions{
					CanAddMembers: true,
				},
				Settings: model.BaseThreadSetting{Title: "Initiator title"},
			},
		},
		quickViewResult: []*model.ThreadDialog{
			{BaseModel: shared.BaseModel{ID: initiatorMemberID}, ContactID: initiatorContactID, ThreadID: threadID, ThreadRole: model.RoleOwner},
		},
	}
	messageStore := &fakeMessageStore{}
	outboxStore := &fakeOutboxStore{}

	svc := &ThreadManagementService{
		tagHooks:       &fakeTagHooks{},
		uow:            fakeUnitOfWork{threadDialogStore: threadDialogStore, messageStore: messageStore, outboxStore: outboxStore},
		privacyChecker: fakePrivacyChecker{},
	}

	_, err := svc.AddMember(context.Background(), &dto.AddMemberRequest{
		ThreadID:           threadID,
		NewMemberContactID: newMemberContactID,
		InitiatorContactID: initiatorContactID,
		NewMemberRole:      model.RoleMember,
	})

	require.NoError(t, err)
	require.NotNil(t, threadDialogStore.lastCreate)
	require.NotNil(t, threadDialogStore.lastCreate.InvitedBy)
	require.Equal(t, initiatorMemberID, *threadDialogStore.lastCreate.InvitedBy)
}

func TestTransfer_AddsMemberRemovesInitiatorAndSendsTransferSystemMessage(t *testing.T) {
	threadID := uuid.New()
	initiatorContactID := uuid.New()
	initiatorMemberID := uuid.New()
	newMemberContactID := uuid.New()
	otherContactID := uuid.New()

	threadDialogStore := &fakeThreadDialogStore{
		fullViewResult: []*model.ThreadDialogExtended{
			{
				BaseModel:  shared.BaseModel{ID: initiatorMemberID, DomainID: 1},
				ContactID:  initiatorContactID,
				ThreadID:   threadID,
				ThreadRole: model.RoleOwner,
				Permissions: model.ThreadPermissions{
					CanAddMembers: true,
				},
				Settings: model.BaseThreadSetting{Title: "Thread title"},
			},
		},
		quickViewResult: []*model.ThreadDialog{
			{BaseModel: shared.BaseModel{ID: uuid.New()}, ContactID: newMemberContactID, ThreadID: threadID, ThreadRole: model.RoleMember},
			{BaseModel: shared.BaseModel{ID: uuid.New()}, ContactID: otherContactID, ThreadID: threadID, ThreadRole: model.RoleMember},
		},
	}
	messageStore := &fakeMessageStore{}
	outboxStore := &fakeOutboxStore{}

	svc := &ThreadManagementService{
		tagHooks:       &fakeTagHooks{},
		uow:            fakeUnitOfWork{threadDialogStore: threadDialogStore, messageStore: messageStore, outboxStore: outboxStore},
		privacyChecker: fakePrivacyChecker{},
	}

	newMemberID, err := svc.Transfer(context.Background(), &dto.TransferThreadRequest{
		ThreadID:           threadID,
		NewMemberContactID: newMemberContactID,
		InitiatorContactID: initiatorContactID,
		NewMemberRole:      model.RoleMember,
	})

	require.NoError(t, err)
	require.NotEqual(t, uuid.Nil, newMemberID)
	require.NotNil(t, threadDialogStore.lastCreate)
	require.NotNil(t, threadDialogStore.lastCreate.InvitedBy)
	require.Equal(t, initiatorMemberID, *threadDialogStore.lastCreate.InvitedBy)
	require.Equal(t, initiatorMemberID, threadDialogStore.lastDeleteID)
	require.NotNil(t, threadDialogStore.lastReason)
	require.Equal(t, memberTransferedLeaveReason, *threadDialogStore.lastReason)
	require.NotNil(t, messageStore.lastSavedSystemMessage)
	require.NotNil(t, messageStore.lastSavedSystemMessage.System)
	require.Equal(t, memberTransferedSystemMessageType, messageStore.lastSavedSystemMessage.System.Type)
	require.Equal(t, initiatorMemberID, messageStore.lastSavedSystemMessage.System.Metadata["transferred_member_id"])
	require.Equal(t, newMemberID, messageStore.lastSavedSystemMessage.System.Metadata["new_member_id"])
	require.GreaterOrEqual(t, len(outboxStore.published), 1)
}

// TestAddMember_SystemCall_RecordsSenderWithoutMembership guards the fix for the
// 0000 sender_id: a trusted-orchestrator (schema/engine) call whose initiator is
// not a thread member must skip permission checks yet still record the initiator
// contact as the system message sender, with no Member enrichment.
func TestAddMember_SystemCall_RecordsSenderWithoutMembership(t *testing.T) {
	threadID := uuid.New()
	initiatorContactID := uuid.New() // schema contact, NOT a member of the thread
	newMemberContactID := uuid.New()

	threadDialogStore := &fakeThreadDialogStore{
		// Neither initiator nor target are existing members.
		fullViewResult: nil,
		quickViewResult: []*model.ThreadDialog{
			{BaseModel: shared.BaseModel{ID: uuid.New()}, ContactID: uuid.New(), ThreadID: threadID, ThreadRole: model.RoleMember},
		},
	}
	messageStore := &fakeMessageStore{}
	outboxStore := &fakeOutboxStore{}

	svc := &ThreadManagementService{
		tagHooks:       &fakeTagHooks{},
		uow:            fakeUnitOfWork{threadDialogStore: threadDialogStore, messageStore: messageStore, outboxStore: outboxStore},
		privacyChecker: fakePrivacyChecker{},
	}

	_, err := svc.AddMember(context.Background(), &dto.AddMemberRequest{
		ThreadID:           threadID,
		NewMemberContactID: newMemberContactID,
		InitiatorContactID: initiatorContactID,
		NewMemberRole:      model.RoleMember,
		DomainID:           1,
		SystemCall:         true,
	})

	require.NoError(t, err)
	require.NotNil(t, messageStore.lastSavedSystemMessage)
	// Sender is recorded from the initiator contact even though it is not a member.
	require.Equal(t, initiatorContactID, messageStore.lastSavedSystemMessage.From.ID)
	require.Equal(t, initiatorContactID, messageStore.lastSavedSystemMessage.SenderID)
	// No Member enrichment: the actor is not a thread member.
	require.Nil(t, messageStore.lastSavedSystemMessage.Member)
}

// TestRemoveMember_SystemCall_RecordsSenderWithoutMembership is the RemoveMember
// counterpart of the system-call sender-attribution guard.
func TestRemoveMember_SystemCall_RecordsSenderWithoutMembership(t *testing.T) {
	threadID := uuid.New()
	initiatorContactID := uuid.New() // schema contact, NOT a member
	targetID := uuid.New()
	targetContactID := uuid.New()

	threadDialogStore := &fakeThreadDialogStore{
		// initiatorPair nil: the orchestrator is not a member of the thread.
		targetPair: &model.ThreadDialogExtended{
			BaseModel:  shared.BaseModel{ID: targetID, DomainID: 1},
			ContactID:  targetContactID,
			ThreadID:   threadID,
			ThreadRole: model.RoleMember,
		},
		quickViewResult: []*model.ThreadDialog{
			{BaseModel: shared.BaseModel{ID: targetID}, ContactID: targetContactID, ThreadID: threadID, ThreadRole: model.RoleMember},
		},
	}
	messageStore := &fakeMessageStore{}
	outboxStore := &fakeOutboxStore{}

	svc := &ThreadManagementService{
		tagHooks: &fakeTagHooks{},
		uow:      fakeUnitOfWork{threadDialogStore: threadDialogStore, messageStore: messageStore, outboxStore: outboxStore},
	}

	err := svc.RemoveMember(context.Background(), &dto.RemoveMemberRequest{
		TargetMemberID:     targetID,
		InitiatorContactID: initiatorContactID,
		SystemCall:         true,
	})

	require.NoError(t, err)
	require.NotNil(t, messageStore.lastSavedSystemMessage)
	require.Equal(t, initiatorContactID, messageStore.lastSavedSystemMessage.From.ID)
	require.Equal(t, initiatorContactID, messageStore.lastSavedSystemMessage.SenderID)
	require.Nil(t, messageStore.lastSavedSystemMessage.Member)
}

// goneMemberDialogStore is a dialog store whose member already left the
// thread, as when another call removed the member after this one read it.
type goneMemberDialogStore struct {
	*fakeThreadDialogStore
}

func (goneMemberDialogStore) Delete(context.Context, uuid.UUID, *string) error {
	return errors.NotFound("no thread member found to delete")
}

// TestRemoveMember_MemberAlreadyLeft covers a second removal of the same member: it fails as
// not found and announces no second leave.
func TestRemoveMember_MemberAlreadyLeft(t *testing.T) {
	threadID := uuid.New()
	targetID := uuid.New()
	targetContactID := uuid.New()

	threadDialogStore := &fakeThreadDialogStore{
		targetPair: &model.ThreadDialogExtended{
			BaseModel:  shared.BaseModel{ID: targetID, DomainID: 1},
			ContactID:  targetContactID,
			ThreadID:   threadID,
			ThreadRole: model.RoleMember,
		},
		quickViewResult: []*model.ThreadDialog{
			{BaseModel: shared.BaseModel{ID: uuid.New()}, ContactID: uuid.New(), ThreadID: threadID, ThreadRole: model.RoleOwner},
		},
	}
	messageStore := &fakeMessageStore{}
	outboxStore := &fakeOutboxStore{}
	botControl := &fakeBotControlStore{}
	tagHooks := &fakeTagHooks{}

	svc := &ThreadManagementService{
		tagHooks: tagHooks,
		uow: fakeUnitOfWork{
			threadDialogStore: goneMemberDialogStore{threadDialogStore},
			messageStore:      messageStore,
			outboxStore:       outboxStore,
			botControlStore:   botControl,
		},
	}

	err := svc.RemoveMember(context.Background(), &dto.RemoveMemberRequest{
		TargetMemberID: targetID,
		SystemCall:     true,
	})

	require.Error(t, err)
	require.Equal(t, codes.NotFound, errors.Code(err))
	require.Nil(t, messageStore.lastSavedSystemMessage, "no second member_removed message")
	require.Empty(t, outboxStore.published, "no second member.left")
	require.Empty(t, tagHooks.left)
	require.Zero(t, botControl.restoreCalls, "bot control is not restored for a member who left earlier")
}

// TestTransfer_InitiatorAlreadyLeft covers a transfer by a member who left the thread in the
// meantime: it fails as not found before anything is announced, which rolls the new member back.
func TestTransfer_InitiatorAlreadyLeft(t *testing.T) {
	threadID := uuid.New()
	initiatorContactID := uuid.New()

	threadDialogStore := &fakeThreadDialogStore{
		fullViewResult: []*model.ThreadDialogExtended{
			{
				BaseModel:   shared.BaseModel{ID: uuid.New(), DomainID: 1},
				ContactID:   initiatorContactID,
				ThreadID:    threadID,
				ThreadRole:  model.RoleMember,
				Permissions: model.ThreadPermissions{CanAddMembers: true},
			},
		},
	}
	messageStore := &fakeMessageStore{}
	outboxStore := &fakeOutboxStore{}
	botControl := &fakeBotControlStore{}
	tagHooks := &fakeTagHooks{}

	svc := &ThreadManagementService{
		tagHooks: tagHooks,
		uow: fakeUnitOfWork{
			threadDialogStore: goneMemberDialogStore{threadDialogStore},
			messageStore:      messageStore,
			outboxStore:       outboxStore,
			botControlStore:   botControl,
		},
		privacyChecker: fakePrivacyChecker{},
	}

	_, err := svc.Transfer(context.Background(), &dto.TransferThreadRequest{
		ThreadID:           threadID,
		NewMemberContactID: uuid.New(),
		InitiatorContactID: initiatorContactID,
		NewMemberRole:      model.RoleMember,
	})

	require.Error(t, err)
	require.Equal(t, codes.NotFound, errors.Code(err))
	require.Nil(t, messageStore.lastSavedSystemMessage, "no transfer message")
	require.Empty(t, outboxStore.published, "no member.left or member.joined")
	require.Empty(t, tagHooks.left)
	require.Zero(t, botControl.clearCalls, "bot control stays as it was")
}

func TestTransfer_ReturnsValidationErrorWhenInitiatorIsNil(t *testing.T) {
	svc := &ThreadManagementService{tagHooks: &fakeTagHooks{}}

	_, err := svc.Transfer(context.Background(), &dto.TransferThreadRequest{
		ThreadID:           uuid.New(),
		NewMemberContactID: uuid.New(),
		InitiatorContactID: uuid.Nil,
		NewMemberRole:      model.RoleMember,
	})

	require.Error(t, err)
}

var (
	_ store.UnitOfWork        = fakeUnitOfWork{}
	_ store.ThreadDialogStore = (*fakeThreadDialogStore)(nil)
	_ store.ThreadStore       = nil
	_ store.OutboxStore       = (*fakeOutboxStore)(nil)
	_ store.MessageStore      = (*fakeMessageStore)(nil)
	_                         = dto.AddMemberRequest{}
)
