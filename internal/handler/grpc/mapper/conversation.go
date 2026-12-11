package mapper

import (
	impb "github.com/webitel/im-thread-service/gen/go/thread/v1"
	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/service/dto"
	"github.com/webitel/im-thread-service/internal/utils"
)

var conversationCloseReasons = map[model.ConversationCloseReason]impb.ConversationCloseReason{
	model.ConversationCloseReasonFlowEnd:     impb.ConversationCloseReason_CONVERSATION_CLOSE_REASON_FLOW_END,
	model.ConversationCloseReasonFlowErr:     impb.ConversationCloseReason_CONVERSATION_CLOSE_REASON_FLOW_ERR,
	model.ConversationCloseReasonClientLeave: impb.ConversationCloseReason_CONVERSATION_CLOSE_REASON_CLIENT_LEAVE,
	model.ConversationCloseReasonAgentLeave:  impb.ConversationCloseReason_CONVERSATION_CLOSE_REASON_AGENT_LEAVE,
	model.ConversationCloseReasonFlowLost:    impb.ConversationCloseReason_CONVERSATION_CLOSE_REASON_FLOW_LOST,
}

func ListConversationsInput(in *impb.ListConversationsRequest) *dto.ListConversationsInput {
	return &dto.ListConversationsInput{
		ThreadID:   utils.IDsParser(in.GetThreadId()),
		DomainID:   int(in.GetDomainId()),
		CallerID:   utils.IDsParser(in.GetCallerId()),
		SystemCall: in.GetSystemCall(),
		Page:       int(in.GetPage()),
		Size:       int(in.GetSize()),
	}
}

func Conversation(c *model.Conversation) *impb.Conversation {
	out := &impb.Conversation{
		Id:        c.ID.String(),
		ThreadId:  c.ThreadID.String(),
		DomainId:  int32(c.DomainID), //nolint:gosec // G115: domain ids reach the service as int32 proto fields
		CreatedAt: c.CreatedAt.UnixMilli(),
	}

	if c.ClosedAt != nil {
		out.ClosedAt = c.ClosedAt.UnixMilli()
	}

	if c.CloseReason != nil {
		out.CloseReason = conversationCloseReasons[*c.CloseReason]
	}

	return out
}
