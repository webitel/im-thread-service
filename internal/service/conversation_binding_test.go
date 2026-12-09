package service

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/event"
	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/domain/shared"
	"github.com/webitel/im-thread-service/internal/store"
)

func TestOpensConversation(t *testing.T) {
	t.Parallel()

	founder, added := ptr(model.RoleOwner), ptr(model.RoleMember)

	cases := []struct {
		name         string
		ownerBotRole *model.ThreadRole
		open         bool
		senderRole   *model.ThreadRole
		senderIsBot  bool
		invited      bool
		msgType      model.MessageType
		want         bool
	}{
		{name: "customer opens one", ownerBotRole: founder, senderRole: founder, msgType: model.MessageTypeText, want: true},
		{name: "customer document opens one", ownerBotRole: founder, senderRole: founder, msgType: model.MessageTypeFile, want: true},
		{name: "one is already open", ownerBotRole: founder, open: true, senderRole: founder, msgType: model.MessageTypeText},
		{name: "no owner bot", senderRole: founder, msgType: model.MessageTypeText},
		{name: "owner bot added later", ownerBotRole: added, senderRole: founder, msgType: model.MessageTypeText},
		{name: "system message", ownerBotRole: founder, senderRole: founder, msgType: model.MessageTypeSystem},
		{name: "bot", ownerBotRole: founder, senderRole: founder, senderIsBot: true, msgType: model.MessageTypeText},
		{name: "agent", ownerBotRole: founder, senderRole: added, invited: true, msgType: model.MessageTypeText},
		{name: "owner added by someone", ownerBotRole: founder, senderRole: founder, invited: true, msgType: model.MessageTypeText},
		{name: "non-member", ownerBotRole: founder, msgType: model.MessageTypeText},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			thread := &model.ConversationThread{OwnerBotRole: tc.ownerBotRole, SenderRole: tc.senderRole, SenderIsBot: tc.senderIsBot}
			if tc.open {
				thread.ConversationID = ptr(uuid.New())
			}

			if tc.invited {
				thread.SenderInvitedBy = ptr(uuid.New())
			}

			assert.Equal(t, tc.want, opensConversation(thread, tc.msgType))
		})
	}
}

// conversationFixture is a customer thread founded by the customer and its
// owner bot, with an agent, on the stateful conversation fake.
type conversationFixture struct {
	convs    *fakeConversationStore
	outbox   *fakeOutboxStore
	uow      fakeUnitOfWork
	threadID uuid.UUID
	customer uuid.UUID
	bot      uuid.UUID
	agent    uuid.UUID
	saved    []*model.Message
}

func newConversationFixture(t *testing.T) *conversationFixture {
	t.Helper()

	f := &conversationFixture{
		convs:    newFakeConversationStore(),
		outbox:   &fakeOutboxStore{},
		threadID: uuid.New(),
		customer: uuid.New(),
		bot:      uuid.New(),
		agent:    uuid.New(),
	}

	f.convs.addThread(f.threadID, 1, true)
	f.convs.addMember(f.threadID, f.customer, false, model.RoleOwner)
	f.convs.addMember(f.threadID, f.bot, true, model.RoleOwner)
	f.convs.addMember(f.threadID, f.agent, false, model.RoleMember)

	f.uow = fakeUnitOfWork{conversationStore: f.convs, outboxStore: f.outbox}

	return f
}

// save stands in for a MessageStore Save*: it assigns an id and records what
// it was asked to store.
func (f *conversationFixture) save(_ context.Context, msg *model.Message) (*model.Message, error) {
	saved := *msg
	saved.ID = uuid.New()
	f.saved = append(f.saved, &saved)

	return &saved, nil
}

func (f *conversationFixture) message(from uuid.UUID, typ model.MessageType) *model.Message {
	return &model.Message{ThreadID: f.threadID, DomainID: 1, From: shared.Peer{ID: from}, Type: typ}
}

func (f *conversationFixture) send(t *testing.T, from uuid.UUID, typ model.MessageType) *model.Message {
	t.Helper()

	saved, err := saveInConversation(t.Context(), f.uow, f.message(from, typ), f.save, nil)
	require.NoError(t, err)

	return saved
}

func (f *conversationFixture) openedEvents() []*event.ConversationOpened {
	var out []*event.ConversationOpened

	for _, p := range f.outbox.published {
		if e, ok := p.event.(*event.ConversationOpened); ok {
			out = append(out, e)
		}
	}

	return out
}

func TestSaveInConversation_CustomerOpensAndOthersJoin(t *testing.T) {
	t.Parallel()

	f := newConversationFixture(t)

	greeting := f.send(t, f.bot, model.MessageTypeText)
	assert.Nil(t, greeting.ConversationID, "a bot greeting before the customer writes has no conversation")
	assert.Empty(t, f.openedEvents())

	first := f.send(t, f.customer, model.MessageTypeText)
	require.NotNil(t, first.ConversationID, "the customer's first message opens a conversation")

	conv, err := f.convs.FindOpen(t.Context(), f.threadID, 1)
	require.NoError(t, err)
	assert.Equal(t, *first.ConversationID, conv.ID, "the message is stored with the conversation it opened")

	opened := f.openedEvents()
	require.Len(t, opened, 1)
	assert.Equal(t, conv.ID, opened[0].ConversationID)
	assert.Equal(t, f.threadID, opened[0].ThreadID)
	assert.Equal(t, "im_thread."+f.threadID.String()+".conversation.opened.v1", f.outbox.published[0].topic)

	for _, from := range []uuid.UUID{f.customer, f.bot, f.agent} {
		assert.Equal(t, first.ConversationID, f.send(t, from, model.MessageTypeText).ConversationID, "later messages join the open conversation")
	}

	assert.Equal(t, first.ConversationID, f.send(t, uuid.Nil, model.MessageTypeSystem).ConversationID)
	assert.Len(t, f.openedEvents(), 1, "only the first message opens")
}

func TestSaveInConversation_AfterClose(t *testing.T) {
	t.Parallel()

	f := newConversationFixture(t)
	first := f.send(t, f.customer, model.MessageTypeText)

	_, err := f.convs.Close(t.Context(), *first.ConversationID, 1, model.ConversationCloseReasonClientLeave)
	require.NoError(t, err)

	assert.Nil(t, f.send(t, f.agent, model.MessageTypeText).ConversationID, "an agent without an open conversation writes without one")
	assert.Nil(t, f.send(t, f.bot, model.MessageTypeText).ConversationID)

	next := f.send(t, f.customer, model.MessageTypeText)
	require.NotNil(t, next.ConversationID)
	assert.NotEqual(t, *first.ConversationID, *next.ConversationID, "the customer's next message opens a new conversation")
	assert.Len(t, f.openedEvents(), 2)
}

// A thread founded by people (a customer and a person, or an internal one):
// a bot added to it later becomes its owner bot, but no conversation opens
// there.
func TestSaveInConversation_BotAddedToCustomerPersonThread(t *testing.T) {
	t.Parallel()

	f := newConversationFixture(t)
	f.convs.ownerBotAddedLater(f.threadID)

	person := uuid.New()
	f.convs.addMember(f.threadID, person, false, model.RoleOwner)

	for _, from := range []uuid.UUID{f.customer, person, f.bot, f.agent} {
		assert.Nil(t, f.send(t, from, model.MessageTypeText).ConversationID)
	}

	assert.Empty(t, f.openedEvents())
}

func TestSaveInConversation_GivenConversation(t *testing.T) {
	t.Parallel()

	f := newConversationFixture(t)
	original := f.send(t, f.customer, model.MessageTypeText)

	_, err := f.convs.Close(t.Context(), *original.ConversationID, 1, model.ConversationCloseReasonFlowEnd)
	require.NoError(t, err)

	saved, err := saveInConversation(t.Context(), f.uow, f.message(f.customer, model.MessageTypeText), f.save,
		(&retryPlan{conversationID: original.ConversationID}).conversation())
	require.NoError(t, err)
	assert.Equal(t, original.ConversationID, saved.ConversationID, "a retry joins its original's conversation")
	assert.Len(t, f.openedEvents(), 1, "a retry never opens one")

	saved, err = saveInConversation(t.Context(), f.uow, f.message(f.customer, model.MessageTypeText), f.save,
		(&retryPlan{}).conversation())
	require.NoError(t, err)
	assert.Nil(t, saved.ConversationID, "a retry of a message without a conversation stays without one")

	var notRetry *retryPlan
	assert.Nil(t, notRetry.conversation())
}

// The conversation is decided for the identity the message is attributed to.
func TestSaveInConversation_SendAsIdentity(t *testing.T) {
	t.Parallel()

	f := newConversationFixture(t)
	msg := f.message(f.customer, model.MessageTypeText)
	msg.SendAs = &f.bot

	saved, err := saveInConversation(t.Context(), f.uow, msg, f.save, nil)
	require.NoError(t, err)
	assert.Nil(t, saved.ConversationID, "attributed to the bot, the message opens nothing")
}

func TestSaveInConversation_Errors(t *testing.T) {
	t.Parallel()

	f := newConversationFixture(t)
	ctx := t.Context()

	unknown := f.message(f.customer, model.MessageTypeText)
	unknown.ThreadID = uuid.New()

	_, err := saveInConversation(ctx, f.uow, unknown, f.save, nil)
	assert.Equal(t, codes.NotFound, errors.Code(err), "an unknown thread fails before anything is saved")
	assert.Empty(t, f.saved)

	saveErr := errors.Internal("save failed")
	_, err = saveInConversation(ctx, f.uow, f.message(f.customer, model.MessageTypeText),
		func(context.Context, *model.Message) (*model.Message, error) { return nil, saveErr }, nil)
	require.ErrorIs(t, err, saveErr)
}

// A failing open or a failing conversation.opened publish fails the send
// before the message is saved.
func TestSaveInConversation_OpenFailuresFailTheSend(t *testing.T) {
	t.Parallel()

	boom := errors.Internal("boom")

	f := newConversationFixture(t)
	failing := f.uow
	failing.conversationStore = failingOpenConversationStore{f.convs, boom}

	_, err := saveInConversation(t.Context(), failing, f.message(f.customer, model.MessageTypeText), f.save, nil)
	require.ErrorIs(t, err, boom)
	assert.Empty(t, f.openedEvents())
	assert.Empty(t, f.saved)

	f = newConversationFixture(t)
	failing = f.uow
	failing.outboxStore = failingOutboxStore{boom}

	_, err = saveInConversation(t.Context(), failing, f.message(f.customer, model.MessageTypeText), f.save, nil)
	require.ErrorIs(t, err, boom)
	assert.Empty(t, f.saved)
}

type failingOpenConversationStore struct {
	*fakeConversationStore

	err error
}

func (s failingOpenConversationStore) Open(context.Context, *model.Conversation) (*model.Conversation, error) {
	return nil, s.err
}

type failingOutboxStore struct{ err error }

func (s failingOutboxStore) Publish(context.Context, string, event.Outboxer) error { return s.err }

func (failingOutboxStore) Cleanup(context.Context, *model.OutboxCleanupOptions) (int64, error) {
	return 0, nil
}

var _ store.OutboxStore = failingOutboxStore{}
