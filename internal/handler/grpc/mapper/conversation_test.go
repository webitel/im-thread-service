package mapper

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"

	impb "github.com/webitel/im-thread-service/gen/go/thread/v1"
	"github.com/webitel/im-thread-service/internal/domain/model"
)

func TestMapHistoryMessage_Conversation(t *testing.T) {
	t.Parallel()

	conversationID := uuid.New()
	deletedAt := time.Now()

	tests := []struct {
		name string
		msg  *model.Message
		want string
	}{
		{name: "message in a conversation", msg: &model.Message{ID: uuid.New(), ConversationID: &conversationID}, want: conversationID.String()},
		{name: "deleted message keeps its conversation", msg: &model.Message{ID: uuid.New(), ConversationID: &conversationID, DeletedAt: &deletedAt}, want: conversationID.String()},
		{name: "message outside any conversation", msg: &model.Message{ID: uuid.New()}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			out := mapHistoryMessage(tt.msg, uuid.Nil)
			assert.Equal(t, tt.want, out.GetConversationId())
		})
	}
}

func TestConversation(t *testing.T) {
	t.Parallel()

	created := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	closed := created.Add(time.Hour)

	tests := []struct {
		name   string
		reason *model.ConversationCloseReason
		closed *time.Time
		want   impb.ConversationCloseReason
	}{
		{name: "open", want: impb.ConversationCloseReason_CONVERSATION_CLOSE_REASON_UNSPECIFIED},
		{name: "flow end", reason: ptr(model.ConversationCloseReasonFlowEnd), closed: &closed, want: impb.ConversationCloseReason_CONVERSATION_CLOSE_REASON_FLOW_END},
		{name: "flow error", reason: ptr(model.ConversationCloseReasonFlowErr), closed: &closed, want: impb.ConversationCloseReason_CONVERSATION_CLOSE_REASON_FLOW_ERR},
		{name: "client leave", reason: ptr(model.ConversationCloseReasonClientLeave), closed: &closed, want: impb.ConversationCloseReason_CONVERSATION_CLOSE_REASON_CLIENT_LEAVE},
		{name: "agent leave", reason: ptr(model.ConversationCloseReasonAgentLeave), closed: &closed, want: impb.ConversationCloseReason_CONVERSATION_CLOSE_REASON_AGENT_LEAVE},
		{name: "flow lost", reason: ptr(model.ConversationCloseReasonFlowLost), closed: &closed, want: impb.ConversationCloseReason_CONVERSATION_CLOSE_REASON_FLOW_LOST},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c := &model.Conversation{
				ID:          uuid.New(),
				DomainID:    1,
				ThreadID:    uuid.New(),
				CreatedAt:   created,
				ClosedAt:    tt.closed,
				CloseReason: tt.reason,
			}

			out := Conversation(c)
			assert.Equal(t, c.ID.String(), out.GetId())
			assert.Equal(t, c.ThreadID.String(), out.GetThreadId())
			assert.Equal(t, created.UnixMilli(), out.GetCreatedAt())
			assert.Equal(t, tt.want, out.GetCloseReason())

			if tt.closed == nil {
				assert.Zero(t, out.GetClosedAt())
			} else {
				assert.Equal(t, closed.UnixMilli(), out.GetClosedAt())
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }
