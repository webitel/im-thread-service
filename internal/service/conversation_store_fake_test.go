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
// thread. fakeUnitOfWork has no rollback, so what a failed transaction opened
// stays opened.
type fakeConversationStore struct {
	mu   sync.Mutex
	conv map[uuid.UUID]*model.Conversation
	now  func() time.Time
}

var _ store.ConversationStore = (*fakeConversationStore)(nil)

func newFakeConversationStore() *fakeConversationStore {
	return &fakeConversationStore{
		conv: map[uuid.UUID]*model.Conversation{},
		now:  func() time.Time { return time.Now().UTC() },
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
	opened.ClosedAt, opened.CloseReason = nil, nil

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
