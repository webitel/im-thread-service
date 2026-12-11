package service

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/event"
	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/domain/shared"
	"github.com/webitel/im-thread-service/internal/service/dto"
	"github.com/webitel/im-thread-service/internal/store"
)

// mergeWorld is an in-memory thread_dialog table behind both the
// ThreadDialogStore and the ThreadMergeStore of a merge test, so a membership
// the merge creates or deletes is what its later reads see.
type mergeWorld struct {
	dialogs []*model.ThreadDialogExtended

	sources    []*model.ThreadMergeSource
	absorbable map[uuid.UUID][]uuid.UUID // survivor -> target threads with the same bot
	absorbed   map[uuid.UUID][]uuid.UUID // survivor -> already recorded

	copiedState [][2]uuid.UUID
	copiedTags  [][4]uuid.UUID
	mergedData  [][2]uuid.UUID
	recorded    []*model.ThreadMerge
	deleted     map[uuid.UUID]string
	created     []*model.ThreadDialogExtended
	locks       []uuid.UUID

	// onListAbsorbable runs before the n-th (1-based) ListAbsorbable call.
	onListAbsorbable func(n int)
	absorbableCalls  int
}

func newMergeWorld() *mergeWorld {
	return &mergeWorld{
		absorbable: map[uuid.UUID][]uuid.UUID{},
		absorbed:   map[uuid.UUID][]uuid.UUID{},
		deleted:    map[uuid.UUID]string{},
	}
}

func (w *mergeWorld) add(threadID, contactID uuid.UUID, role model.ThreadRole, isBot bool) *model.ThreadDialogExtended {
	via := "gate-1"
	d := &model.ThreadDialogExtended{
		BaseModel:   shared.BaseModel{ID: uuid.New(), DomainID: 1},
		ThreadID:    threadID,
		ContactID:   contactID,
		ThreadRole:  role,
		IsBot:       isBot,
		Permissions: model.ThreadPermissions{CanSendMessages: true},
		Settings:    model.BaseThreadSetting{Title: "Support bot"},
	}

	if !isBot {
		d.Via = &via
	}

	w.dialogs = append(w.dialogs, d)

	return d
}

func (w *mergeWorld) active(threadID, contactID uuid.UUID) *model.ThreadDialogExtended {
	for _, d := range w.dialogs {
		if d.ThreadID == threadID && d.ContactID == contactID && d.DeletedAt == nil {
			return d
		}
	}

	return nil
}

// ThreadDialogStore.

func (w *mergeWorld) Create(_ context.Context, d *model.ThreadDialogExtended) (*model.ThreadDialogExtended, error) {
	d.ID = uuid.New()
	w.dialogs = append(w.dialogs, d)
	w.created = append(w.created, d)

	return d, nil
}

func (w *mergeWorld) Delete(_ context.Context, memberID uuid.UUID, leaveReason *string) error {
	for _, d := range w.dialogs {
		if d.ID == memberID {
			now := time.Now()
			d.DeletedAt, d.LeaveReason = &now, leaveReason
			w.deleted[memberID] = *leaveReason

			return nil
		}
	}

	return errors.New("no thread member found to delete")
}

func (w *mergeWorld) AdoptUntrackedBot(context.Context, uuid.UUID, uuid.UUID) (uuid.UUID, error) {
	return uuid.Nil, nil
}

func (w *mergeWorld) GetQuickView(_ context.Context, filter *model.ThreadDialogStoreFilter) ([]*model.ThreadDialog, error) {
	var out []*model.ThreadDialog

	for _, d := range w.dialogs {
		if d.DeletedAt != nil || (len(filter.ThreadIDs) > 0 && d.ThreadID != filter.ThreadIDs[0]) {
			continue
		}

		out = append(out, &model.ThreadDialog{
			BaseModel: d.BaseModel, ContactID: d.ContactID, ThreadID: d.ThreadID,
			ThreadRole: d.ThreadRole, IsBot: d.IsBot, Via: d.Via,
		})
	}

	return out, nil
}

func (w *mergeWorld) GetFullView(context.Context, *model.ThreadDialogStoreFilter) ([]*model.ThreadDialogExtended, error) {
	return nil, nil
}

func (w *mergeWorld) FindActorsPair(context.Context, uuid.UUID, uuid.UUID) (*model.ThreadDialogExtended, *model.ThreadDialogExtended, error) {
	return nil, nil, nil
}

// ThreadMergeStore.

func (w *mergeWorld) ListSources(context.Context, int, uuid.UUID, uuid.UUID) ([]*model.ThreadMergeSource, error) {
	return w.sources, nil
}

func (w *mergeWorld) FindDialog(_ context.Context, threadID, contactID uuid.UUID) (*model.ThreadDialogExtended, error) {
	return w.active(threadID, contactID), nil
}

func (w *mergeWorld) ListAbsorbable(_ context.Context, _ int, survivorID, targetID, _ uuid.UUID) ([]uuid.UUID, error) {
	w.absorbableCalls++
	if w.onListAbsorbable != nil {
		w.onListAbsorbable(w.absorbableCalls)
	}

	var out []uuid.UUID

	for _, id := range w.absorbable[survivorID] {
		if w.active(id, targetID) != nil {
			out = append(out, id)
		}
	}

	return out, nil
}

func (w *mergeWorld) CopyMemberState(_ context.Context, from, to uuid.UUID) error {
	w.copiedState = append(w.copiedState, [2]uuid.UUID{from, to})

	return nil
}

func (w *mergeWorld) CopyTags(_ context.Context, fromThread, fromContact, toThread, toContact uuid.UUID) error {
	w.copiedTags = append(w.copiedTags, [4]uuid.UUID{fromThread, fromContact, toThread, toContact})

	return nil
}

func (w *mergeWorld) MergeThreadData(_ context.Context, absorbedID, survivorID uuid.UUID) error {
	w.mergedData = append(w.mergedData, [2]uuid.UUID{absorbedID, survivorID})

	return nil
}

func (w *mergeWorld) Record(_ context.Context, m *model.ThreadMerge) error {
	w.recorded = append(w.recorded, m)
	w.absorbed[m.SurvivorThreadID] = append(w.absorbed[m.SurvivorThreadID], m.AbsorbedThreadID)

	return nil
}

func (w *mergeWorld) ListAbsorbed(_ context.Context, survivorID, _ uuid.UUID) ([]uuid.UUID, error) {
	return w.absorbed[survivorID], nil
}

var (
	_ store.ThreadDialogStore = (*mergeWorld)(nil)
	_ store.ThreadMergeStore  = (*mergeWorld)(nil)
)

// lockRecorder is a ThreadStore that records the row locks taken.
type lockRecorder struct {
	fakeThreadStore

	world *mergeWorld
}

func (l *lockRecorder) LockForUpdate(_ context.Context, id uuid.UUID) error {
	l.world.locks = append(l.world.locks, id)

	return nil
}

type recordingProviders struct {
	fakeProvidersAdapter

	sent    []*model.Message
	sawJWTs []string
}

func (r *recordingProviders) SendMessage(ctx context.Context, msg *model.Message) error {
	r.sent = append(r.sent, msg)

	if jwt, ok := model.TryGetPayloadFromContext(ctx); ok {
		r.sawJWTs = append(r.sawJWTs, jwt)
	}

	return nil
}

type mergeFixture struct {
	svc       *ThreadManagementService
	world     *mergeWorld
	outbox    *fakeOutboxStore
	bots      *fakeBotControlStore
	convs     *fakeConversationStore
	providers *recordingProviders
	linker    *fakeLinker
	tags      *fakeTagHooks

	req *dto.MergeContactThreadsRequest

	guest, customer, bot uuid.UUID
	survivor, absorbed   uuid.UUID
	guestDialog, botDial *model.ThreadDialogExtended
	oldCustomer, oldBot  *model.ThreadDialogExtended
}

// newMergeFixture builds a guest thread with a bot (the survivor) and, when
// withOld is set, an older direct thread of the customer with the same bot
// that holds an open conversation and bot control.
func newMergeFixture(t *testing.T, withOld bool) *mergeFixture {
	t.Helper()

	f := &mergeFixture{
		world:     newMergeWorld(),
		outbox:    &fakeOutboxStore{},
		convs:     newFakeConversationStore(),
		providers: &recordingProviders{},
		linker:    &fakeLinker{},
		tags:      &fakeTagHooks{},
		guest:     uuid.New(),
		customer:  uuid.New(),
		bot:       uuid.New(),
		survivor:  uuid.New(),
		absorbed:  uuid.New(),
	}

	f.guestDialog = f.world.add(f.survivor, f.guest, model.RoleOwner, false)
	f.botDial = f.world.add(f.survivor, f.bot, model.RoleOwner, true)
	f.convs.addThread(f.survivor, 1, true)
	f.world.sources = []*model.ThreadMergeSource{{ThreadID: f.survivor, DialogID: f.guestDialog.ID, BotContactID: &f.bot, Kind: model.ThreadDirect}}

	f.bots = &fakeBotControlStore{}

	if withOld {
		f.oldCustomer = f.world.add(f.absorbed, f.customer, model.RoleOwner, false)
		f.oldBot = f.world.add(f.absorbed, f.bot, model.RoleOwner, true)
		f.world.absorbable[f.survivor] = []uuid.UUID{f.absorbed}
		f.convs.addThread(f.absorbed, 1, true)

		_, err := f.convs.Open(context.Background(), &model.Conversation{DomainID: 1, ThreadID: f.absorbed})
		require.NoError(t, err)

		f.bots.stackResult = []*model.BotControlStackEntry{{ThreadID: f.absorbed, MemberID: &f.oldBot.ID, ContactID: f.bot}}
	}

	uow := fakeUnitOfWork{
		threadDialogStore: f.world,
		threadMergeStore:  f.world,
		threadStore:       &lockRecorder{world: f.world},
		messageStore:      &fakeMessageStore{},
		outboxStore:       f.outbox,
		botControlStore:   f.bots,
		conversationStore: f.convs,
	}

	f.svc = NewThreadService(nil, uow, nil, nil, f.providers, f.tags, nil, f.linker)
	f.req = &dto.MergeContactThreadsRequest{
		DomainID:        1,
		SourceContactID: f.guest,
		TargetContactID: f.customer,
		SourceSub:       "guest-sub",
		SourceIss:       "im:app",
		TargetSub:       "customer-sub",
		TargetIss:       "https://idp.example",
		TargetName:      "Jane Doe",
		AppID:           "app-1",
	}

	return f
}

func (f *mergeFixture) systemMessages(threadID uuid.UUID, systemType string) []*model.Message {
	var out []*model.Message

	for _, m := range f.providers.sent {
		if m.ThreadID == threadID && m.System != nil && m.System.Type == systemType {
			out = append(out, m)
		}
	}

	return out
}

func outboxOf[T any](outbox *fakeOutboxStore) ([]T, []string) {
	var (
		events []T
		topics []string
	)

	for _, p := range outbox.published {
		if e, ok := p.event.(T); ok {
			events = append(events, e)
			topics = append(topics, p.topic)
		}
	}

	return events, topics
}

func TestMergeContactThreads_HandsOverGuestMembership(t *testing.T) {
	t.Parallel()

	f := newMergeFixture(t, false)
	f.world.dialogs[0].Settings.Title = "Support bot"

	results, err := f.svc.MergeContactThreads(context.Background(), f.req)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, f.survivor, results[0].SurvivorThreadID)
	assert.Empty(t, results[0].AbsorbedThreadIDs)
	assert.False(t, results[0].AlreadyDone)

	// The target's membership is a copy of the guest's, founded by nobody.
	target := f.world.active(f.survivor, f.customer)
	require.NotNil(t, target)
	assert.Equal(t, model.RoleOwner, target.ThreadRole)
	assert.Nil(t, target.InvitedBy)
	assert.False(t, target.IsBot)
	assert.Equal(t, f.guestDialog.Via, target.Via)
	assert.Equal(t, f.guestDialog.Permissions, target.Permissions)
	assert.Equal(t, "Support bot", target.Settings.Title)
	assert.Equal(t, [][2]uuid.UUID{{f.guestDialog.ID, target.ID}}, f.world.copiedState)
	assert.Contains(t, f.world.copiedTags, [4]uuid.UUID{f.survivor, f.guest, f.survivor, f.customer})

	// The guest left with identity_linked and its tags were dropped.
	assert.Equal(t, model.LeaveReasonIdentityLinked, f.world.deleted[f.guestDialog.ID])
	assert.Contains(t, f.tags.left, f.guest)
	assert.Equal(t, []uuid.UUID{f.survivor}, f.world.locks)

	// One identity_linked message, authored by the target, sent to the bot too.
	assert.Empty(t, f.systemMessages(f.survivor, memberRemovedSystemMessageType), "call_center cancels the session on member_removed")
	assert.Empty(t, f.systemMessages(f.survivor, memberTransferedSystemMessageType))

	linked := f.systemMessages(f.survivor, "identity_linked")
	require.Len(t, linked, 1)

	msg := linked[0]
	assert.Equal(t, "Anonymous user logged in as Jane Doe", msg.Body)
	assert.Equal(t, f.customer, msg.SenderID)
	assert.Equal(t, f.customer, msg.From.ID)
	require.NotNil(t, msg.Member)
	assert.Equal(t, target.ID, msg.Member.ID)

	var toBot bool

	for _, r := range msg.To {
		toBot = toBot || (r.ContactID == f.bot && r.IsBot)
		assert.NotEqual(t, f.guest, r.ContactID)
	}

	assert.True(t, toBot, "the bot receives identity_linked")

	assert.Equal(t, map[string]any{
		"source_member_id":    f.guestDialog.ID.String(),
		"source_contact_id":   f.guest.String(),
		"source_sub":          "guest-sub",
		"source_iss":          "im:app",
		"target_member_id":    target.ID.String(),
		"target_contact_id":   f.customer.String(),
		"target_sub":          "customer-sub",
		"target_iss":          "https://idp.example",
		"target_name":         "Jane Doe",
		"absorbed_thread_ids": "",
		"app_id":              "app-1",
	}, msg.System.Metadata)

	for k, v := range msg.System.Metadata {
		assert.IsType(t, "", v, "metadata %s must be a string", k)
	}

	left, leftTopics := outboxOf[*event.MemberLeft](f.outbox)
	require.Len(t, left, 1)
	assert.Equal(t, f.guest, left[0].ContactID)
	assert.Equal(t, "identity_linked", left[0].System.Type)
	assert.Equal(t, "identity_linked", left[0].System.Metadata["leave_reason"])
	assert.Equal(t, "im_thread."+f.survivor.String()+".member."+f.guest.String()+".left.v1", leftTopics[0])

	joined, _ := outboxOf[*event.MemberJoined](f.outbox)
	require.Len(t, joined, 1)
	assert.Equal(t, f.customer, joined[0].ContactID)

	assert.Equal(t, []uuid.UUID{f.survivor}, f.linker.newThreads)
}

func TestMergeContactThreads_AbsorbsTargetThreadWithSameBot(t *testing.T) {
	t.Parallel()

	f := newMergeFixture(t, true)

	results, err := f.svc.MergeContactThreads(context.Background(), f.req)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, []uuid.UUID{f.absorbed}, results[0].AbsorbedThreadIDs)

	// Both threads locked, in id order.
	want := []uuid.UUID{f.survivor, f.absorbed}
	if f.absorbed.String() < f.survivor.String() {
		want = []uuid.UUID{f.absorbed, f.survivor}
	}

	assert.Equal(t, want, f.world.locks)

	// The bot flow stops: the stack is emptied and the controller cleared.
	assert.Equal(t, 1, f.bots.popCalls)
	assert.Equal(t, f.oldBot.ID, f.bots.lastPopMemberID)
	assert.Equal(t, model.BotControlReasonClientLeave, f.bots.lastPopReason)
	assert.Equal(t, 1, f.bots.clearCalls)

	released, _ := outboxOf[*event.BotControlReleased](f.outbox)
	require.Len(t, released, 1)
	assert.Equal(t, f.absorbed, released[0].ThreadID)
	assert.Equal(t, string(model.BotControlReasonClientLeave), released[0].Reason)

	// The open conversation is closed with thread_merged.
	_, err = f.convs.FindOpen(context.Background(), f.absorbed, 1)
	require.ErrorIs(t, err, store.ErrConversationNotFound)

	for _, c := range f.convs.conv {
		if c.ThreadID == f.absorbed {
			require.NotNil(t, c.CloseReason)
			assert.Equal(t, model.ConversationCloseReasonThreadMerged, *c.CloseReason)
		}
	}

	// The customer left the absorbed thread with thread_merged.
	assert.Equal(t, model.LeaveReasonThreadMerged, f.world.deleted[f.oldCustomer.ID])
	assert.Nil(t, f.world.active(f.absorbed, f.customer))

	// thread_merged alone tells why the customer left: no member_removed noise.
	assert.Empty(t, f.systemMessages(f.absorbed, memberRemovedSystemMessageType))

	merged := f.systemMessages(f.absorbed, "thread_merged")
	require.Len(t, merged, 1)
	assert.Equal(t, f.survivor.String(), merged[0].System.Metadata["survivor_thread_id"])

	var customerReceives bool
	for _, r := range merged[0].To {
		customerReceives = customerReceives || r.ContactID == f.customer
	}

	assert.True(t, customerReceives, "the customer learns where the conversation went")

	left, _ := outboxOf[*event.MemberLeft](f.outbox)
	require.Len(t, left, 2)
	assert.Equal(t, f.customer, left[0].ContactID)
	assert.Equal(t, f.absorbed, left[0].ThreadID)
	assert.Equal(t, merged[0].ID, left[0].MessageID, "member.left is anchored to thread_merged")
	require.NotNil(t, left[0].System)
	assert.Equal(t, "thread_merged", left[0].System.Type)
	assert.Equal(t, model.LeaveReasonThreadMerged, left[0].System.Metadata["leave_reason"])

	// Data folded into the survivor and recorded.
	assert.Equal(t, [][2]uuid.UUID{{f.absorbed, f.survivor}}, f.world.mergedData)
	assert.Contains(t, f.world.copiedTags, [4]uuid.UUID{f.absorbed, f.customer, f.survivor, f.customer})
	require.Len(t, f.world.recorded, 1)
	assert.Equal(t, model.ThreadMerge{
		AbsorbedThreadID: f.absorbed, SurvivorThreadID: f.survivor, DomainID: 1,
		SourceContactID: f.guest, TargetContactID: f.customer,
	}, *f.world.recorded[0])

	mergedEvents, topics := outboxOf[*event.ThreadMerged](f.outbox)
	require.Len(t, mergedEvents, 1)
	assert.Equal(t, "im_thread."+f.absorbed.String()+".thread.merged.v1", topics[0])
	assert.Equal(t, f.survivor, mergedEvents[0].SurvivorThreadID)
	assert.Equal(t, f.absorbed, mergedEvents[0].AbsorbedThreadID)
	assert.Equal(t, f.customer, mergedEvents[0].ContactID)
	assert.ElementsMatch(t, []uuid.UUID{f.customer, f.bot}, mergedEvents[0].Participants)

	linked := f.systemMessages(f.survivor, "identity_linked")
	require.Len(t, linked, 1)
	assert.Equal(t, f.absorbed.String(), linked[0].System.Metadata["absorbed_thread_ids"])
}

func TestMergeContactThreads_RetryIsAlreadyDone(t *testing.T) {
	t.Parallel()

	f := newMergeFixture(t, true)

	_, err := f.svc.MergeContactThreads(context.Background(), f.req)
	require.NoError(t, err)

	published, sent := len(f.outbox.published), len(f.providers.sent)
	f.world.sources[0].HandedOver = true

	results, err := f.svc.MergeContactThreads(context.Background(), f.req)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.True(t, results[0].AlreadyDone)
	assert.Equal(t, []uuid.UUID{f.absorbed}, results[0].AbsorbedThreadIDs)

	assert.Len(t, f.outbox.published, published, "a retry publishes nothing")
	assert.Len(t, f.providers.sent, sent, "a retry writes no message")
	assert.Len(t, f.world.created, 1)
	assert.Len(t, f.world.recorded, 1)
	assert.Equal(t, []uuid.UUID{f.survivor}, f.linker.newThreads, "identification runs once")
}

func TestMergeContactThreads_TargetAlreadyMember(t *testing.T) {
	t.Parallel()

	f := newMergeFixture(t, false)
	existing := f.world.add(f.survivor, f.customer, model.RoleOwner, false)

	results, err := f.svc.MergeContactThreads(context.Background(), f.req)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.False(t, results[0].AlreadyDone)

	assert.Empty(t, f.world.created)
	assert.Equal(t, model.LeaveReasonIdentityLinked, f.world.deleted[f.guestDialog.ID])

	joined, _ := outboxOf[*event.MemberJoined](f.outbox)
	assert.Empty(t, joined)

	linked := f.systemMessages(f.survivor, "identity_linked")
	require.Len(t, linked, 1)
	assert.Equal(t, existing.ID.String(), linked[0].System.Metadata["target_member_id"])
}

func TestMergeContactThreads_SourceLeftMeanwhile(t *testing.T) {
	t.Parallel()

	f := newMergeFixture(t, false)
	now := time.Now()
	f.guestDialog.DeletedAt = &now

	results, err := f.svc.MergeContactThreads(context.Background(), f.req)
	require.NoError(t, err)
	assert.Empty(t, results)
	assert.Empty(t, f.outbox.published)
}

func TestMergeContactThreads_NoBotNoAbsorption(t *testing.T) {
	t.Parallel()

	f := newMergeFixture(t, true)
	f.world.sources[0].BotContactID = nil

	results, err := f.svc.MergeContactThreads(context.Background(), f.req)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Empty(t, results[0].AbsorbedThreadIDs)
	assert.NotNil(t, f.world.active(f.absorbed, f.customer))
	assert.Zero(t, f.bots.popCalls)
}

func TestMergeContactThreads_GroupSurvivorNoAbsorption(t *testing.T) {
	t.Parallel()

	f := newMergeFixture(t, true)
	f.world.sources[0].Kind = model.ThreadGroup

	results, err := f.svc.MergeContactThreads(context.Background(), f.req)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Empty(t, results[0].AbsorbedThreadIDs)
	// membership is still handed over
	assert.NotNil(t, f.world.active(f.survivor, f.customer))
	assert.Nil(t, f.world.active(f.survivor, f.guest))
	assert.NotNil(t, f.world.active(f.absorbed, f.customer))
	assert.Empty(t, f.world.recorded)
}

// fixedOperators reports the listed contacts as operators.
type fixedOperators struct {
	fakeContactInfo

	operators map[uuid.UUID]bool
	err       error
}

func (f *fixedOperators) IsOperator(_ context.Context, contactID uuid.UUID, _ int) (bool, error) {
	return f.operators[contactID], f.err
}

func TestMergeContactThreads_SurvivorMembers(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		operator   bool
		lookupErr  error
		noInfo     bool
		wantAbsorb bool
	}{
		{name: "operator member absorbs", operator: true, wantAbsorb: true},
		{name: "foreign member blocks absorption", operator: false},
		{name: "lookup failure blocks absorption", operator: true, lookupErr: errors.New("contacts down")},
		{name: "no contact info blocks absorption", noInfo: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newMergeFixture(t, true)
			member := uuid.New()
			f.world.add(f.survivor, member, model.RoleMember, false)

			if !tc.noInfo {
				f.svc.contactInfo = &fixedOperators{
					operators: map[uuid.UUID]bool{member: tc.operator},
					err:       tc.lookupErr,
				}
			}

			results, err := f.svc.MergeContactThreads(context.Background(), f.req)
			require.NoError(t, err)
			require.Len(t, results, 1)
			assert.NotNil(t, f.world.active(f.survivor, f.customer))

			if tc.wantAbsorb {
				assert.Equal(t, []uuid.UUID{f.absorbed}, results[0].AbsorbedThreadIDs)
			} else {
				assert.Empty(t, results[0].AbsorbedThreadIDs)
				assert.NotNil(t, f.world.active(f.absorbed, f.customer))
				assert.Empty(t, f.world.recorded)
			}
		})
	}
}

func TestMergeContactThreads_Validation(t *testing.T) {
	t.Parallel()

	same := uuid.New()

	tests := []struct {
		name string
		req  *dto.MergeContactThreadsRequest
	}{
		{name: "nil", req: nil},
		{name: "no domain", req: &dto.MergeContactThreadsRequest{SourceContactID: uuid.New(), TargetContactID: uuid.New()}},
		{name: "no source", req: &dto.MergeContactThreadsRequest{DomainID: 1, TargetContactID: uuid.New()}},
		{name: "no target", req: &dto.MergeContactThreadsRequest{DomainID: 1, SourceContactID: uuid.New()}},
		{name: "same contact", req: &dto.MergeContactThreadsRequest{DomainID: 1, SourceContactID: same, TargetContactID: same}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			svc := NewThreadService(nil, fakeUnitOfWork{}, nil, nil, nil, &fakeTagHooks{}, nil, nil)

			_, err := svc.MergeContactThreads(context.Background(), tt.req)
			require.Equal(t, codes.InvalidArgument, errors.Code(err))
		})
	}
}

func TestMergeContactThreads_AbsorbedThreadStopsEveryBot(t *testing.T) {
	t.Parallel()

	f := newMergeFixture(t, true)

	// A child bot runs on top of the owner bot; popping it would hand control
	// back to the owner bot, which must not start in a closed thread.
	child := f.world.add(f.absorbed, uuid.New(), model.RoleMember, true)
	f.bots.stackResult = []*model.BotControlStackEntry{
		{ThreadID: f.absorbed, MemberID: &f.oldBot.ID, ContactID: f.bot, Position: 0},
		{ThreadID: f.absorbed, MemberID: &child.ID, ContactID: child.ContactID, Position: 1},
	}
	f.bots.newTopEntry = &model.BotControlStackEntry{ThreadID: f.absorbed, MemberID: &f.oldBot.ID, ContactID: f.bot}

	_, err := f.svc.MergeContactThreads(context.Background(), f.req)
	require.NoError(t, err)

	assert.Equal(t, 2, f.bots.popCalls, "every stack entry is popped")
	assert.Equal(t, f.oldBot.ID, f.bots.lastPopMemberID, "top first, owner last")
	assert.Equal(t, 1, f.bots.clearCalls)

	granted, _ := outboxOf[*event.BotControlGranted](f.outbox)
	assert.Empty(t, granted, "no bot is granted control in an absorbed thread")

	released, _ := outboxOf[*event.BotControlReleased](f.outbox)
	require.Len(t, released, 1, "only the active controller is released")
	assert.Equal(t, child.ID, released[0].MemberID)
	assert.Equal(t, 1, released[0].Position)
	assert.Nil(t, released[0].NextMemberID)
	assert.Equal(t, string(model.BotControlReasonClientLeave), released[0].Reason)
}

func TestMergeContactThreads_DropsEndUserJWT(t *testing.T) {
	t.Parallel()

	f := newMergeFixture(t, true)
	ctx := model.WithJWTPayload(context.Background(), "end-user-jwt")

	_, err := f.svc.MergeContactThreads(ctx, f.req)
	require.NoError(t, err)

	created, _ := outboxOf[*event.MessageCreated](f.outbox)

	types := map[string]bool{}

	for _, e := range created {
		require.NotNil(t, e.System)
		types[e.System.Type] = true
		assert.NotContains(t, e.ExternalMetadata, model.XJWTPayload, "system message %s", e.System.Type)
	}

	assert.Equal(t, map[string]bool{"identity_linked": true, "thread_merged": true}, types)
	assert.NotEmpty(t, f.providers.sent)
	assert.Empty(t, f.providers.sawJWTs, "providers are called without the end-user JWT")
}

func TestMergeContactThreads_LocksInOnePassWhenSetGrows(t *testing.T) {
	t.Parallel()

	f := newMergeFixture(t, true)

	late := uuid.New()
	f.world.add(late, f.customer, model.RoleOwner, false)
	f.world.add(late, f.bot, model.RoleOwner, true)
	f.convs.addThread(late, 1, true)

	// The late thread shows up only once the first attempt holds its locks.
	f.world.onListAbsorbable = func(n int) {
		if n == 2 {
			f.world.absorbable[f.survivor] = append(f.world.absorbable[f.survivor], late)
		}
	}

	results, err := f.svc.MergeContactThreads(context.Background(), f.req)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.ElementsMatch(t, []uuid.UUID{f.absorbed, late}, results[0].AbsorbedThreadIDs)

	sorted := func(ids ...uuid.UUID) []uuid.UUID {
		out := slices.Clone(ids)
		slices.SortFunc(out, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })

		return out
	}

	first := sorted(f.survivor, f.absorbed)
	second := sorted(f.survivor, f.absorbed, late)

	assert.Equal(t, append(first, second...), f.world.locks,
		"the rolled-back attempt and the re-run each lock in one id-ordered pass")
	assert.Len(t, f.world.created, 1, "the rolled-back attempt wrote nothing")
}
