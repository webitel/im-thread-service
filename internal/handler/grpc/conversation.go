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
	ReportFlowLost(ctx context.Context, threadID, memberID, conversationID string) error
	BatchReportFlowLost(ctx context.Context, batch []*model.ConversationFlowLost) error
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

	result := ""
	if conversation != uuid.Nil {
		result = conversation.String()
	}

	return &impb.BeginConversationResponse{
		ConversationId: result,
	}, nil
}

func (s *ConversationServer) ReportFlowLost(
	ctx context.Context,
	in *impb.ReportFlowLostRequest,
) (*impb.ReportFlowLostResponse, error) {
	if err := s.lifecycle.ReportFlowLost(
		ctx,
		in.GetThreadId(),
		in.GetMemberId(),
		in.GetConversationId(),
	); err != nil {
		return nil, err
	}

	return &impb.ReportFlowLostResponse{}, nil
}

func (s *ConversationServer) BatchReportFlowLost(
	ctx context.Context,
	in *impb.BatchReportFlowLostRequest,
) (*impb.BatchReportFlowLostResponse, error) {
	batch := make([]*model.ConversationFlowLost, 0, len(in.GetRequests()))

	for _, lost := range in.GetRequests() {
		batch = append(batch, &model.ConversationFlowLost{
			ConversationID: lost.GetConversationId(),
			MemberID:       lost.GetMemberId(),
			ThreadID:       lost.GetThreadId(),
		})
	}

	if err := s.lifecycle.BatchReportFlowLost(ctx, batch); err != nil {
		return nil, err
	}

	return &impb.BatchReportFlowLostResponse{}, nil
}
