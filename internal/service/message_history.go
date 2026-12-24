package service

import (
	"context"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/service/dto"
	"github.com/webitel/im-thread-service/internal/store"
	queryobject "github.com/webitel/im-thread-service/internal/store/query_object"
)

type MessageHistoryStore interface {
	Search(ctx context.Context, query queryobject.QueryObject) ([]*model.Message, error)
}

type MessageRevisionStore interface {
	Search(ctx context.Context, messageID uuid.UUID, domainID int32, callerID uuid.UUID) ([]*model.MessageChangeEntry, error)
}

type FileAccessStore interface {
	Find(ctx context.Context, fileID int64, domainID int32, callerID uuid.UUID, systemCall bool) (*model.FileAccess, error)
}

type MessageHistoryService struct {
	messageHistoryStore  MessageHistoryStore
	messageRevisionStore MessageRevisionStore
	fileAccessStore      FileAccessStore
}

func NewMessageHistory(
	messageHistoryStore store.MessageHistory,
	messageRevisionStore store.MessageRevisionStore,
	fileAccessStore store.FileAccessStore,
) *MessageHistoryService {
	return &MessageHistoryService{
		messageHistoryStore:  messageHistoryStore,
		messageRevisionStore: messageRevisionStore,
		fileAccessStore:      fileAccessStore,
	}
}

func (s *MessageHistoryService) CheckFileAccess(ctx context.Context, in *dto.CheckFileAccessRequest) (*model.FileAccess, error) {
	const op = "service.message_history.check_file_access"

	if in == nil || in.FileID <= 0 {
		return nil, errors.InvalidArgument("file id is required", errors.WithID(op))
	}

	if in.DomainID <= 0 {
		return nil, errors.InvalidArgument("domain is required", errors.WithID(op))
	}

	if !in.SystemCall && in.CallerID == uuid.Nil {
		return nil, errors.InvalidArgument("caller identity is required", errors.WithID(op))
	}

	access, err := s.fileAccessStore.Find(ctx, in.FileID, in.DomainID, in.CallerID, in.SystemCall)
	if err != nil {
		if errors.Is(err, store.ErrFileNotVisible) {
			return nil, errors.NotFound("file not found", errors.WithID(op+".not_found"))
		}

		return nil, err
	}

	return access, nil
}

func (s *MessageHistoryService) GetRevisions(ctx context.Context, in *dto.GetMessageRevisionsRequest) ([]*model.MessageChangeEntry, error) {
	if in == nil || in.MessageID == uuid.Nil {
		return nil, errors.InvalidArgument("message id is required", errors.WithID("service.message_history.get_revisions"))
	}

	if in.CallerID == uuid.Nil {
		return nil, errors.InvalidArgument("caller identity is required", errors.WithID("service.message_history.get_revisions"))
	}

	entries, err := s.messageRevisionStore.Search(ctx, in.MessageID, in.DomainID, in.CallerID)
	if err != nil {
		if errors.Is(err, store.ErrMessageNotVisible) {
			return nil, errors.Forbidden(
				"message history is not available: the message does not exist or the caller is not a member of its thread",
				errors.WithID("service.message_history.get_revisions.not_allowed"),
			)
		}

		return nil, err
	}

	return entries, nil
}

func (s *MessageHistoryService) Search(ctx context.Context, hmiDTO *dto.HistoryMessageInputDTO) (model.MessageSlice, queryobject.PageInfo[queryobject.MessageHistoryCursor], error) {
	var empty queryobject.PageInfo[queryobject.MessageHistoryCursor]

	if hmiDTO == nil {
		return nil, empty, errors.InvalidArgument("search request is required", errors.WithID("service.message_history.search"))
	}

	if hmiDTO.SystemCall && hmiDTO.DomainID <= 0 {
		return nil, empty, errors.InvalidArgument("domain is required", errors.WithID("service.message_history.search"))
	}

	if !hmiDTO.SystemCall && hmiDTO.CallerID == uuid.Nil {
		return nil, empty, errors.InvalidArgument("caller identity is required", errors.WithID("service.message_history.search"))
	}

	if hmiDTO.ConversationID != uuid.Nil && (len(hmiDTO.ThreadIDs) != 1 || hmiDTO.ThreadIDs[0] == uuid.Nil) {
		return nil, empty, errors.InvalidArgument("conversation filter requires thread_id", errors.WithID("service.message_history.search"))
	}

	query := queryobject.NewMessageHistoryQuery().
		WithFields(withThreadIDField(hmiDTO.Fields, hmiDTO.ThreadIDs)).
		WithCursor(hmiDTO.Cursor).
		WithDomainIDsFilter(hmiDTO.DomainID).
		WithIDsFilter(hmiDTO.IDs...).
		WithSenderIDsFilter(hmiDTO.SenderIDs...).
		WithThreadIDsFilter(hmiDTO.ThreadIDs...).
		WithConversationFilter(hmiDTO.ConversationID).
		WithLimit(hmiDTO.Size).
		WithTypeFilter(hmiDTO.Types...).
		WithSystemMessageAllowList(hmiDTO.SystemMessageAllowListTypes).
		WithoutRetried()

	if !hmiDTO.SystemCall {
		query = query.WithCallerLimitation(hmiDTO.CallerID, hmiDTO.ThreadIDs)
	}

	if len(hmiDTO.ThreadIDs) == 0 {
		query = query.WithSurvivorThread()
	}

	historyMessages, err := s.messageHistoryStore.Search(ctx, query)
	if err != nil {
		return nil, queryobject.PageInfo[queryobject.MessageHistoryCursor]{}, err
	}

	replaceAbsorbedThreads(historyMessages, hmiDTO.ThreadIDs)

	pageInfo, err := query.BuildPageInfo(&historyMessages, func(m *model.Message) (queryobject.MessageHistoryCursor, error) {
		return queryobject.MessageHistoryCursor{
			ID: m.ID,
		}, nil
	})
	if err != nil {
		return nil, queryobject.PageInfo[queryobject.MessageHistoryCursor]{}, err
	}

	return historyMessages, pageInfo, nil
}

// withThreadIDField makes sure thread_id is read when the history is scoped
// to threads: it tells a message of an absorbed thread (see replaceAbsorbedThreads).
func withThreadIDField(fields []string, threadIDs []uuid.UUID) []string {
	if len(fields) == 0 || len(threadIDs) == 0 || slices.Contains(fields, "thread_id") {
		return fields
	}

	return append(slices.Clone(fields), "thread_id")
}

// replaceAbsorbedThreads returns the messages of a thread absorbed by a contact
// merge under the thread the caller can open: the requested one, or without a
// thread filter the last survivor they are an active member of; without one the
// message stays in its own thread. The thread a message was posted in moves to
// OriginThreadID; seq stays the one of that thread.
func replaceAbsorbedThreads(messages []*model.Message, requested []uuid.UUID) {
	for _, m := range messages {
		if m == nil || m.ThreadID == uuid.Nil || slices.Contains(requested, m.ThreadID) {
			continue
		}

		target := m.SurvivorThreadID
		if len(requested) > 0 {
			target = &requested[0]
		}

		if target == nil {
			continue
		}

		origin := m.ThreadID
		m.OriginThreadID = &origin
		m.ThreadID = *target
	}
}

func (s *MessageHistoryService) SearchMessages(ctx context.Context, req *dto.SearchMessagesInputDTO) (model.MessageSlice, queryobject.PageInfo[queryobject.MessageHistoryCursor], error) {
	var empty queryobject.PageInfo[queryobject.MessageHistoryCursor]

	if req == nil {
		return nil, empty, errors.InvalidArgument(
			"search term is required",
			errors.WithID("service.message_history.search_messages"),
		)
	}

	term := strings.TrimSpace(req.Term)
	if term == "" || utf8.RuneCountInString(term) > 256 {
		return nil, empty, errors.InvalidArgument("search term is required", errors.WithID("service.message_history.search_messages"))
	}

	if req.CallerID == uuid.Nil {
		return nil, empty, errors.InvalidArgument("caller identity is required", errors.WithID("service.message_history.search_messages"))
	}

	query := queryobject.NewMessageSearchQuery().
		WithFields(withThreadIDField(req.Fields, req.ThreadIDs)).
		WithTermFilter(term).
		WithDomainIDFilter(req.DomainID).
		WithThreadIDsFilter(req.ThreadIDs...).
		WithSenderIDsFilter(req.SenderIDs...).
		WithTypeFilter(req.Types...).
		WithCallerScope(req.CallerID).
		WithLimit(req.Size).
		WithCursor(req.Cursor).
		WithSystemMessageAllowList(req.SystemMessageAllowListTypes)

	if len(req.ThreadIDs) == 0 {
		query = query.WithSurvivorThread()
	}

	messages, err := s.messageHistoryStore.Search(ctx, query)
	if err != nil {
		return nil, empty, err
	}

	replaceAbsorbedThreads(messages, req.ThreadIDs)

	pageInfo, err := query.BuildPageInfo(&messages, func(m *model.Message) (queryobject.MessageHistoryCursor, error) {
		return queryobject.MessageHistoryCursor{
			ID: m.ID,
		}, nil
	})
	if err != nil {
		return nil, empty, err
	}

	return messages, pageInfo, nil
}

func (s *MessageHistoryService) SearchLeftThreads(ctx context.Context, req *dto.LeftThreadsMessageHistoryInputDTO) (model.MessageSlice, queryobject.PageInfo[queryobject.MessageHistoryCursor], error) {
	fields := req.Fields
	if len(fields) > 0 && !slices.Contains(fields, "member") {
		fields = append(fields, "member")
	}

	query := queryobject.NewLeftThreadsMessageHistoryQueryObject().
		WithFields(fields).
		WithDomainIDFilter(req.DomainID).
		WithThreadIDFilter(req.ThreadID).
		WithSenderIDsFilter(req.SenderIDs...).
		WithTypesFilter(req.Types...).
		WithPeriodFilter(req.PeriodFrom, req.PeriodTo).
		WithLimit(req.Size).
		WithCursor(req.Cursor).
		WithSystemMessageAllowList(req.SystemMessageAllowListTypes).
		WithoutRetried()

	historyMessages, err := s.messageHistoryStore.Search(ctx, query)
	if err != nil {
		return nil, queryobject.PageInfo[queryobject.MessageHistoryCursor]{}, err
	}

	pageInfo, err := query.BuildPageInfo(&historyMessages, func(m *model.Message) (queryobject.MessageHistoryCursor, error) {
		return queryobject.MessageHistoryCursor{
			ID: m.ID,
		}, nil
	})
	if err != nil {
		return nil, queryobject.PageInfo[queryobject.MessageHistoryCursor]{}, err
	}

	return historyMessages, pageInfo, nil
}
