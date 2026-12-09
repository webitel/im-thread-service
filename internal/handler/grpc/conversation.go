package grpc

import (
	"context"

	"github.com/google/uuid"

	impb "github.com/webitel/im-thread-service/gen/go/thread/v1"
)

type ConversationLifecycler interface {
	Begin(ctx context.Context, threadID, memberID, startMessageID uuid.UUID, domainID int64) (uuid.UUID, error)
}

var _ impb.ConversationServiceServer = (*ConversationServer)(nil)

type ConversationServer struct {
	impb.UnimplementedConversationServiceServer

	lifecycle ConversationLifecycler
}

func NewConversationServer(lifecycle ConversationLifecycler) *ConversationServer {
	return &ConversationServer{
		lifecycle: lifecycle,
	}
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
