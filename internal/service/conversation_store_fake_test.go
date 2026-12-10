package service

import (
	"context"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/store"
)

// fakeConversationStore is an in-memory store.ConversationStore. Like the
// unique index in the database, it refuses a second open conversation of a
// thread. Threads and members exist once added (addThread, addMember) and
// are what LockThread reports. fakeUnitOfWork has no rollback, so what a
// failed transaction opened stays opened.
type fakeConversationStore struct {
	mu      sync.Mutex
	conv    map[uuid.UUID]*model.Conversation
	threads map[uuid.UUID]*fakeConversationThread
	now     func() time.Time
}

// BeginConversation implements [store.ConversationStore].
func (f *fakeConversationStore) BeginConversation(ctx context.Context, threadID, memberID, startMessageID uuid.UUID, domainID int64) (uuid.UUID, error) {
	panic("unimplemented")
}

type fakeConversationThread struct {
	domainID     int
	ownerBotRole *model.ThreadRole
	members      map[uuid.UUID]fakeConversationMember
}

type fakeConversationMember struct {
	isBot     bool
	role      model.ThreadRole
	invitedBy *uuid.UUID
}

var _ store.ConversationStore = (*fakeConversationStore)(nil)

func newFakeConversationStore() *fakeConversationStore {
	return &fakeConversationStore{
		conv:    map[uuid.UUID]*model.Conversation{},
		threads: map[uuid.UUID]*fakeConversationThread{},
		now:     func() time.Time { return time.Now().UTC() },
	}
}

func (f *fakeConversationStore) Open(_ context.Context, conv *model.Conversation) (*model.Conversation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, c := range f.conv {
		if c.ThreadID == conv.ThreadID && c.IsOpen() {
			return nil, errors.Internal("thread already has an open conversation")
		}
	}

	opened := *conv
	if opened.ID == uuid.Nil {
		opened.ID = uuid.Must(uuid.NewV7())
	}

	opened.CreatedAt = f.now()
	opened.ClosedAt, opened.CloseReason, opened.FlowEndedAt = nil, nil, nil

	f.conv[opened.ID] = &opened
	out := opened

	return &out, nil
}

func (f *fakeConversationStore) FindOpen(_ context.Context, threadID uuid.UUID, domainID int) (*model.Conversation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, c := range f.conv {
		if c.ThreadID == threadID && c.DomainID == domainID && c.IsOpen() {
			out := *c

			return &out, nil
		}
	}

	return nil, store.ErrConversationNotFound
}

func (f *fakeConversationStore) Get(_ context.Context, id uuid.UUID, domainID int) (*model.Conversation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	c, ok := f.conv[id]
	if !ok || c.DomainID != domainID {
		return nil, store.ErrConversationNotFound
	}

	out := *c

	return &out, nil
}

func (f *fakeConversationStore) Close(_ context.Context, id uuid.UUID, domainID int, reason model.ConversationCloseReason) (*model.Conversation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	c, ok := f.conv[id]
	if !ok || c.DomainID != domainID || !c.IsOpen() {
		return nil, store.ErrConversationNotFound
	}

	now := f.now()
	c.ClosedAt, c.CloseReason = &now, &reason
	out := *c

	return &out, nil
}

func (f *fakeConversationStore) MarkFlowEnded(_ context.Context, id uuid.UUID, domainID int) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if c, ok := f.conv[id]; ok && c.DomainID == domainID && c.IsOpen() && c.FlowEndedAt == nil {
		now := f.now()
		c.FlowEndedAt = &now
	}

	return nil
}

func (f *fakeConversationStore) ClearFlowEnded(_ context.Context, threadID uuid.UUID, domainID int) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, c := range f.conv {
		if c.ThreadID == threadID && c.DomainID == domainID && c.IsOpen() {
			c.FlowEndedAt = nil
		}
	}

	return nil
}

// addThread registers a thread founded by its owner bot, or one without an
// owner bot when withOwnerBot is false.
func (f *fakeConversationStore) addThread(threadID uuid.UUID, domainID int, withOwnerBot bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	th := &fakeConversationThread{domainID: domainID, members: map[uuid.UUID]fakeConversationMember{}}

	if withOwnerBot {
		role := model.RoleOwner
		th.ownerBotRole = &role
	}

	f.threads[threadID] = th
}

// ownerBotAddedLater turns an added thread into one founded by people, whose
// owner bot was added afterwards.
func (f *fakeConversationStore) ownerBotAddedLater(threadID uuid.UUID) {
	f.mu.Lock()
	defer f.mu.Unlock()

	role := model.RoleMember
	f.threads[threadID].ownerBotRole = &role
}

// addMember registers an active member of an added thread. A founder
// (model.RoleOwner) was added by nobody; any other role was added by someone.
func (f *fakeConversationStore) addMember(threadID, contactID uuid.UUID, isBot bool, role model.ThreadRole) {
	f.mu.Lock()
	defer f.mu.Unlock()

	m := fakeConversationMember{isBot: isBot, role: role}
	if role != model.RoleOwner {
		inviter := uuid.New()
		m.invitedBy = &inviter
	}

	f.threads[threadID].members[contactID] = m
}

func (f *fakeConversationStore) LockThread(_ context.Context, threadID uuid.UUID, domainID int, senderID uuid.UUID) (*model.ConversationThread, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	th, ok := f.threads[threadID]
	if !ok || th.domainID != domainID {
		return nil, errors.NotFound("thread not found")
	}

	state := &model.ConversationThread{ThreadID: threadID, DomainID: domainID, OwnerBotRole: th.ownerBotRole}

	for _, c := range f.conv {
		if c.ThreadID == threadID && c.IsOpen() {
			id := c.ID
			state.ConversationID = &id
		}
	}

	if m, ok := th.members[senderID]; ok {
		role := m.role
		state.SenderIsBot, state.SenderRole, state.SenderInvitedBy = m.isBot, &role, m.invitedBy
	}

	return state, nil
}

// noConversationStore is fakeUnitOfWork's default: every thread is one
// without conversations, so tests that do not care never open one.
type noConversationStore struct{}

// BeginConversation implements [store.ConversationStore].
func (n noConversationStore) BeginConversation(ctx context.Context, threadID, memberID, startMessageID uuid.UUID, domainID int64) (uuid.UUID, error) {
	panic("unimplemented")
}

var _ store.ConversationStore = noConversationStore{}

func (noConversationStore) LockThread(_ context.Context, threadID uuid.UUID, domainID int, _ uuid.UUID) (*model.ConversationThread, error) {
	return &model.ConversationThread{ThreadID: threadID, DomainID: domainID}, nil
}

func (noConversationStore) Open(context.Context, *model.Conversation) (*model.Conversation, error) {
	return nil, errors.Internal("noConversationStore: Open is not expected; inject newFakeConversationStore()")
}

func (noConversationStore) FindOpen(context.Context, uuid.UUID, int) (*model.Conversation, error) {
	return nil, store.ErrConversationNotFound
}

func (noConversationStore) Get(context.Context, uuid.UUID, int) (*model.Conversation, error) {
	return nil, store.ErrConversationNotFound
}

func (noConversationStore) Close(context.Context, uuid.UUID, int, model.ConversationCloseReason) (*model.Conversation, error) {
	return nil, store.ErrConversationNotFound
}

func (noConversationStore) MarkFlowEnded(context.Context, uuid.UUID, int) error {
	return nil
}

func (noConversationStore) ClearFlowEnded(context.Context, uuid.UUID, int) error {
	return nil
}
