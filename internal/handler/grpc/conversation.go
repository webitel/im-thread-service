package grpc

import (
	"context"

	"github.com/google/uuid"

	impb "github.com/webitel/im-thread-service/gen/go/thread/v1"
	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/handler/grpc/mapper"
	"github.com/webitel/im-thread-service/internal/service/dto"
	"github.com/webitel/im-thread-service/internal/utils"
)

type ConversationLifecycler interface {
	Begin(ctx context.Context, threadID, memberID, startMessageID uuid.UUID, domainID int64) (uuid.UUID, error)
}

type ConversationLister interface {
	List(ctx context.Context, in *dto.ListConversationsInput) ([]*model.Conversation, bool, error)
}

var _ impb.ConversationServiceServer = (*ConversationServer)(nil)

type ConversationServer struct {
	impb.UnimplementedConversationServiceServer

	lifecycle ConversationLifecycler
	lister    ConversationLister
}

func NewConversationServer(lifecycle ConversationLifecycler, lister ConversationLister) *ConversationServer {
	return &ConversationServer{
		lifecycle: lifecycle,
		lister:    lister,
	}
}

func (s *ConversationServer) ListConversations(
	ctx context.Context,
	in *impb.ListConversationsRequest,
) (*impb.ListConversationsResponse, error) {
	convs, next, err := s.lister.List(ctx, mapper.ListConversationsInput(in))
	if err != nil {
		return nil, err
	}

	return &impb.ListConversationsResponse{
		Items: utils.Map(convs, mapper.Conversation),
		Next:  next,
	}, nil
}

func (s *ConversationServer) BeginConversation(
	ctx context.Context,
	in *impb.BeginConversationRequest,
) (*impb.BeginConversationResponse, error) {
	var (
		threadID, _       = uuid.Parse(in.GetThreadId())
		memberID, _       = uuid.Parse(in.GetMemberId())
		startMessageID, _ = uuid.Parse(in.GetStartMessageId())
	)

	conversation, err := s.lifecycle.Begin(ctx, threadID, memberID, startMessageID, int64(in.GetDomainId()))
	if err != nil {
		return nil, err
	}

	result := conversation.String()
	if result == uuid.Nil.String() {
		result = ""
	}

	return &impb.BeginConversationResponse{
		ConversationId: result,
	}, nil
}
