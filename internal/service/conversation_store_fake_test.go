package service

import (
	"bytes"
	"context"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/store"
)

// fakeConversationStore refuses a second open conversation of a thread, like the unique
// index. It has no rollback: what a failed transaction opened stays.
type fakeConversationStore struct {
	mu      sync.Mutex
	conv    map[uuid.UUID]*model.Conversation
	threads map[uuid.UUID]*fakeConversationThread
	now     func() time.Time
}

// BatchReportFlowLost implements [store.ConversationStore].
func (f *fakeConversationStore) BatchReportFlowLost(ctx context.Context, batch []*model.ConversationFlowLost) ([]*model.Conversation, error) {
	panic("unimplemented")
}

// ReportFlowLost implements [store.ConversationStore].
func (f *fakeConversationStore) ReportFlowLost(ctx context.Context, threadID, memberID, conversationID string) (*model.Conversation, error) {
	panic("unimplemented")
}

// BeginConversation implements [store.ConversationStore].
func (f *fakeConversationStore) BeginConversation(ctx context.Context, threadID, memberID, startMessageID uuid.UUID, domainID int64) (*model.Conversation, error) {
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

func (f *fakeConversationStore) List(_ context.Context, threadID uuid.UUID, domainID, offset, limit int) ([]*model.Conversation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []*model.Conversation

	for _, c := range f.conv {
		if c.ThreadID == threadID && (domainID == 0 || c.DomainID == domainID) {
			cp := *c
			out = append(out, &cp)
		}
	}

	slices.SortFunc(out, func(a, b *model.Conversation) int {
		if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
			return c
		}

		return bytes.Compare(b.ID[:], a.ID[:])
	})

	if offset >= len(out) {
		return nil, nil
	}

	return out[offset:min(offset+limit, len(out))], nil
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

// addThread with withOwnerBot false adds a thread without an owner bot.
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

// ownerBotAddedLater makes a thread founded by people, its owner bot added later.
func (f *fakeConversationStore) ownerBotAddedLater(threadID uuid.UUID) {
	f.mu.Lock()
	defer f.mu.Unlock()

	role := model.RoleMember
	f.threads[threadID].ownerBotRole = &role
}

// addMember: a founder (model.RoleOwner) was added by nobody, others by someone.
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

// noConversationStore is the default: no thread keeps conversations.
type noConversationStore struct{}

// BatchReportFlowLost implements [store.ConversationStore].
func (n noConversationStore) BatchReportFlowLost(ctx context.Context, batch []*model.ConversationFlowLost) ([]*model.Conversation, error) {
	panic("unimplemented")
}

// ReportFlowLost implements [store.ConversationStore].
func (n noConversationStore) ReportFlowLost(ctx context.Context, threadID, memberID, conversationID string) (*model.Conversation, error) {
	panic("unimplemented")
}

// BeginConversation implements [store.ConversationStore].
func (n noConversationStore) BeginConversation(ctx context.Context, threadID, memberID, startMessageID uuid.UUID, domainID int64) (*model.Conversation, error) {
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

func (noConversationStore) List(context.Context, uuid.UUID, int, int, int) ([]*model.Conversation, error) {
	return nil, nil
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
