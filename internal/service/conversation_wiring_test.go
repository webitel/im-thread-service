package service

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/webitel/im-thread-service/internal/domain/event"
	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/domain/shared"
	"github.com/webitel/im-thread-service/internal/service/dto"
)

// withConversations makes the retry fixture's thread a customer thread: the
// sender is the customer, the recipient its owner bot; both founded it.
func (f *retryFixture) withConversations() *fakeConversationStore {
	convs := newFakeConversationStore()
	convs.addThread(f.thread.ID, 1, true)
	convs.addMember(f.thread.ID, f.sender.ID, false, model.RoleOwner)
	convs.addMember(f.thread.ID, f.recipient.ID, true, model.RoleOwner)

	uow := f.svc.uow.(fakeUnitOfWork)
	uow.conversationStore = convs
	f.svc.uow = uow

	return convs
}

func (f *retryFixture) published() (created []*event.MessageCreated, opened []*event.ConversationOpened, deleted []*event.MessageDeleted) {
	for _, p := range f.outbox.published {
		switch e := p.event.(type) {
		case *event.MessageCreated:
			created = append(created, e)
		case *event.ConversationOpened:
			opened = append(opened, e)
		case *event.MessageDeleted:
			deleted = append(deleted, e)
		}
	}

	return created, opened, deleted
}

// Every send path of the message service writes through saveInConversation:
// the customer's message opens a conversation and its created event carries
// it.
func TestMessageService_SendPathsBindConversation(t *testing.T) {
	t.Parallel()

	paths := map[string]func(f *retryFixture) (uuid.UUID, error){
		"text": func(f *retryFixture) (uuid.UUID, error) {
			resp, err := f.svc.SendText(context.Background(), &dto.SendTextRequest{From: f.sender, To: f.recipient, DomainID: 1, Body: "synthetic"})
			if err != nil {
				return uuid.Nil, err
			}

			return resp.ID, nil
		},
		"document": func(f *retryFixture) (uuid.UUID, error) {
			resp, err := f.svc.SendDocument(context.Background(), &dto.SendDocumentRequest{
				From: f.sender, To: f.recipient, DomainID: 1,
				Document: dto.DocumentRequest{Documents: []*dto.Document{{ID: 42, Name: "synthetic.pdf"}}},
			})
			if err != nil {
				return uuid.Nil, err
			}

			return resp.ID, nil
		},
		"location": func(f *retryFixture) (uuid.UUID, error) {
			saved, err := f.svc.SendLocation(context.Background(), &model.Message{
				ID: uuid.New(), DomainID: 1, From: f.sender, SendTo: f.recipient, Type: model.MessageTypeLocation,
				Location: &model.MessageLocation{Latitude: 50.45, Longitude: 30.52},
			})
			if err != nil {
				return uuid.Nil, err
			}

			return saved.ID, nil
		},
		"contact": func(f *retryFixture) (uuid.UUID, error) {
			saved, err := f.svc.SendContact(context.Background(), &model.Message{
				ID: uuid.New(), DomainID: 1, From: f.sender, SendTo: f.recipient, Type: model.MessageTypeContact,
				Contact: &model.MessageContact{PhoneNumber: ptr("+380000000000")},
			})
			if err != nil {
				return uuid.Nil, err
			}

			return saved.ID, nil
		},
		"interactive": func(f *retryFixture) (uuid.UUID, error) {
			saved, err := f.svc.SendInteractive(context.Background(), &model.Message{
				ID: uuid.New(), DomainID: 1, From: f.sender, SendTo: f.recipient, Type: model.MessageTypeInteractive,
				Interactive: &model.MessageInteractive{},
			})
			if err != nil {
				return uuid.Nil, err
			}

			return saved.ID, nil
		},
	}

	for name, send := range paths {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newRetryFixture()
			convs := f.withConversations()

			id, err := send(f)
			require.NoError(t, err)

			conv, err := convs.FindOpen(t.Context(), f.thread.ID, 1)
			require.NoError(t, err, "the customer's message opens a conversation")

			created, opened, _ := f.published()
			require.Len(t, opened, 1)
			require.Len(t, created, 1)
			assert.Equal(t, &conv.ID, created[0].ConversationID, "the created event carries the conversation")
			assert.Equal(t, id, created[0].MessageID)
			assert.IsType(t, &event.ConversationOpened{}, f.outbox.published[0].event, "conversation.opened precedes message.created")
		})
	}

	t.Run("the bot's text, document and forward open nothing", func(t *testing.T) {
		t.Parallel()

		f := newRetryFixture()
		convs := f.withConversations()
		f.sender, f.recipient = f.recipient, f.sender
		f.msgStore.forwardSources = []*model.Message{{ID: uuid.New(), Type: model.MessageTypeText, Body: "synthetic", SenderID: f.sender.ID}}

		for _, send := range []func(f *retryFixture) (uuid.UUID, error){paths["text"], paths["document"]} {
			_, err := send(f)
			require.NoError(t, err)
		}

		_, err := f.svc.ForwardMessages(context.Background(), &dto.ForwardMessagesRequest{
			From: f.sender, To: f.recipient, DomainID: 1, MessageIDs: []uuid.UUID{f.msgStore.forwardSources[0].ID},
		})
		require.NoError(t, err)

		_, err = convs.FindOpen(context.Background(), f.thread.ID, 1)
		require.Error(t, err, "no conversation was opened")

		created, opened, _ := f.published()
		assert.Empty(t, opened)
		require.Len(t, created, 3)

		for _, c := range created {
			assert.Nil(t, c.ConversationID)
		}
	})

	t.Run("forward: the first copy opens, the next joins", func(t *testing.T) {
		t.Parallel()

		f := newRetryFixture()
		convs := f.withConversations()
		f.msgStore.forwardSources = []*model.Message{
			{ID: uuid.New(), Type: model.MessageTypeText, Body: "synthetic one", SenderID: f.sender.ID},
			{ID: uuid.New(), Type: model.MessageTypeText, Body: "synthetic two", SenderID: f.sender.ID},
		}

		resp, err := f.svc.ForwardMessages(context.Background(), &dto.ForwardMessagesRequest{
			From: f.sender, To: f.recipient, DomainID: 1,
			MessageIDs: []uuid.UUID{f.msgStore.forwardSources[0].ID, f.msgStore.forwardSources[1].ID},
		})
		require.NoError(t, err)
		require.NotNil(t, resp)

		conv, err := convs.FindOpen(context.Background(), f.thread.ID, 1)
		require.NoError(t, err)

		created, opened, _ := f.published()
		require.Len(t, opened, 1)
		require.Len(t, created, 2)

		for _, c := range created {
			assert.Equal(t, &conv.ID, c.ConversationID)
		}
	})

	t.Run("system message joins the open conversation", func(t *testing.T) {
		t.Parallel()

		f := newRetryFixture()
		convs := f.withConversations()

		_, err := paths["text"](f)
		require.NoError(t, err)

		conv, err := convs.FindOpen(context.Background(), f.thread.ID, 1)
		require.NoError(t, err)

		saved, err := f.svc.SendSystemMessage(context.Background(), &model.Message{
			DomainID: 1, From: f.recipient, SendTo: f.sender, Type: model.MessageTypeSystem,
			System: &model.MessageSystem{Type: "synthetic", Metadata: map[string]any{}},
		})
		require.NoError(t, err)
		assert.Equal(t, &conv.ID, saved.ConversationID)

		_, opened, _ := f.published()
		assert.Len(t, opened, 1, "a system message never opens one")
	})
}

// A retry on every path that supports one lands in its original's
// conversation even after that one closed, and the replaced original's delete
// event carries it too.
func TestMessageService_RetryJoinsOriginalConversation(t *testing.T) {
	t.Parallel()

	paths := map[string]func(f *retryFixture) (uuid.UUID, error){
		"text": func(f *retryFixture) (uuid.UUID, error) {
			resp, err := f.svc.SendText(context.Background(), &dto.SendTextRequest{
				From: f.sender, To: f.recipient, DomainID: 1, Body: "again", RetryOf: &f.originalID,
			})
			if err != nil {
				return uuid.Nil, err
			}

			return resp.ID, nil
		},
		"document": func(f *retryFixture) (uuid.UUID, error) {
			resp, err := f.svc.SendDocument(context.Background(), &dto.SendDocumentRequest{
				From: f.sender, To: f.recipient, DomainID: 1, RetryOf: &f.originalID,
				Document: dto.DocumentRequest{Documents: []*dto.Document{{ID: 42, Name: "synthetic.pdf"}}},
			})
			if err != nil {
				return uuid.Nil, err
			}

			return resp.ID, nil
		},
		"location": func(f *retryFixture) (uuid.UUID, error) {
			saved, err := f.svc.SendLocation(context.Background(), &model.Message{
				ID: uuid.New(), DomainID: 1, From: f.sender, SendTo: f.recipient, Type: model.MessageTypeLocation,
				Location: &model.MessageLocation{Latitude: 50.45, Longitude: 30.52}, RetryOf: &f.originalID,
			})
			if err != nil {
				return uuid.Nil, err
			}

			return saved.ID, nil
		},
		"contact": func(f *retryFixture) (uuid.UUID, error) {
			saved, err := f.svc.SendContact(context.Background(), &model.Message{
				ID: uuid.New(), DomainID: 1, From: f.sender, SendTo: f.recipient, Type: model.MessageTypeContact,
				Contact: &model.MessageContact{PhoneNumber: ptr("+380000000000")}, RetryOf: &f.originalID,
			})
			if err != nil {
				return uuid.Nil, err
			}

			return saved.ID, nil
		},
	}

	for name, send := range paths {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newRetryFixture()
			convs := f.withConversations()
			original := uuid.New()
			f.target().ConversationID = &original

			id, err := send(f)
			require.NoError(t, err)
			f.requireReplaced(t, id)

			created, opened, deleted := f.published()
			require.Len(t, created, 1)
			assert.Equal(t, &original, created[0].ConversationID, "the replacement joins the original's conversation")
			assert.Empty(t, opened, "a retry never opens one")

			_, err = convs.FindOpen(context.Background(), f.thread.ID, 1)
			require.Error(t, err, "no conversation was opened")

			require.Len(t, deleted, 1)
			assert.Equal(t, &original, deleted[0].ConversationID, "the replaced original keeps its conversation")
		})
	}
}

// The thread manager's system messages (member removed, here) join the open
// conversation too.
func TestThreadManager_SystemMessageJoinsConversation(t *testing.T) {
	t.Parallel()

	initiatorMemberID, initiatorContactID := uuid.New(), uuid.New()
	targetID, targetContactID := uuid.New(), uuid.New()
	threadID := uuid.New()

	convs := newFakeConversationStore()
	convs.addThread(threadID, 1, true)
	convs.addMember(threadID, uuid.New(), false, model.RoleOwner)

	conv, err := convs.Open(context.Background(), &model.Conversation{ThreadID: threadID, DomainID: 1})
	require.NoError(t, err)

	threadDialogStore := &fakeThreadDialogStore{
		initiatorPair: &model.ThreadDialogExtended{
			BaseModel:   shared.BaseModel{ID: initiatorMemberID, DomainID: 1},
			ContactID:   initiatorContactID,
			ThreadID:    threadID,
			ThreadRole:  model.RoleOwner,
			Permissions: model.ThreadPermissions{CanAddMembers: true, CanRemoveMembers: true},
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
		},
	}
	messageStore := &fakeMessageStore{}
	outbox := &fakeOutboxStore{}

	svc := &ThreadManagementService{
		tagHooks: &fakeTagHooks{},
		uow: fakeUnitOfWork{
			threadDialogStore: threadDialogStore,
			messageStore:      messageStore,
			outboxStore:       outbox,
			conversationStore: convs,
		},
	}

	require.NoError(t, svc.RemoveMember(context.Background(), &dto.RemoveMemberRequest{
		TargetMemberID:     targetID,
		InitiatorContactID: initiatorContactID,
	}))

	require.NotNil(t, messageStore.lastSavedSystemMessage)
	assert.Equal(t, &conv.ID, messageStore.lastSavedSystemMessage.ConversationID)

	var created *event.MessageCreated

	for _, p := range outbox.published {
		if e, ok := p.event.(*event.MessageCreated); ok {
			created = e
		}
	}

	require.NotNil(t, created)
	assert.Equal(t, &conv.ID, created.ConversationID)
}
