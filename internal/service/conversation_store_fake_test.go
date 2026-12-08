package service

import (
	"context"
	"sync"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/store"
)

// fakeConversationStore is an in-memory store.ConversationStore with the same
// invariants as the postgres one: required fields, one open conversation per
// thread, caller-chosen ids unique, close idempotent with a known reason,
// every read and write scoped to the domain. It does not model threads or
// messages: Open does not check that they exist, and thread.conversation_id
// is not kept. fakeUnitOfWork has no rollback, so what a failed transaction
// opened stays opened.
type fakeConversationStore struct {
	mu    sync.Mutex
	conv  map[uuid.UUID]*model.Conversation
	order []uuid.UUID
	now   func() time.Time
}

var _ store.ConversationStore = (*fakeConversationStore)(nil)

func newFakeConversationStore() *fakeConversationStore {
	return &fakeConversationStore{
		conv: map[uuid.UUID]*model.Conversation{},
		now:  func() time.Time { return time.Now().UTC() },
	}
}

func (f *fakeConversationStore) Open(_ context.Context, conv *model.Conversation) (*model.Conversation, error) {
	if conv == nil || conv.ThreadID == uuid.Nil || conv.FirstMessageID == uuid.Nil || conv.DomainID <= 0 {
		return nil, errors.InvalidArgument("thread_id, domain_id and first_message_id are required")
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	if _, taken := f.conv[conv.ID]; taken {
		return nil, errors.New("conversation id already exists", errors.WithCode(codes.AlreadyExists))
	}

	for _, c := range f.conv {
		if c.ThreadID == conv.ThreadID && c.IsOpen() {
			return nil, store.ErrConversationAlreadyOpen
		}
	}

	opened := *conv
	if opened.ID == uuid.Nil {
		opened.ID = uuid.Must(uuid.NewV7())
	}

	opened.CreatedAt = f.now()
	opened.ClosedAt, opened.CloseReason, opened.FlowEndedAt = nil, nil, nil

	f.conv[opened.ID] = &opened
	f.order = append(f.order, opened.ID)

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

func (f *fakeConversationStore) FindLatest(_ context.Context, threadID uuid.UUID, domainID int) (*model.Conversation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for i := len(f.order) - 1; i >= 0; i-- {
		if c := f.conv[f.order[i]]; c.ThreadID == threadID && c.DomainID == domainID {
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

func (f *fakeConversationStore) Close(_ context.Context, id uuid.UUID, domainID int, reason model.ConversationCloseReason) (bool, error) {
	if !reason.Valid() {
		return false, errors.InvalidArgument("unknown conversation close reason")
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	c, ok := f.conv[id]
	if !ok || c.DomainID != domainID || !c.IsOpen() {
		return false, nil
	}

	now := f.now()
	c.ClosedAt, c.CloseReason = &now, &reason

	return true, nil
}
