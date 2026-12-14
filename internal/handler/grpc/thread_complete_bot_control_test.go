package grpc

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	impb "github.com/webitel/im-thread-service/gen/go/thread/v1"
	"github.com/webitel/im-thread-service/internal/service/dto"
)

type completeRecorder struct {
	ThreadManagementService

	got *dto.CompleteBotControlRequest
}

func (r *completeRecorder) CompleteBotControl(_ context.Context, req *dto.CompleteBotControlRequest) error {
	r.got = req

	return nil
}

func TestCompleteBotControl_MapsTheRequest(t *testing.T) {
	t.Parallel()

	threadID, memberID, conversationID := uuid.New(), uuid.New(), uuid.New()

	cases := []struct {
		name string
		in   *impb.CompleteBotControlRequest
		want *dto.CompleteBotControlRequest
	}{
		{
			name: "the schema's conversation and failure",
			in: &impb.CompleteBotControlRequest{
				ThreadId: threadID.String(), MemberId: memberID.String(), DomainId: 7,
				ConversationId: conversationID.String(), Failed: true,
			},
			want: &dto.CompleteBotControlRequest{
				ThreadID: threadID, MemberID: memberID, DomainID: 7,
				ConversationID: &conversationID, Failed: true,
			},
		},
		{
			name: "no conversation: the open one",
			in:   &impb.CompleteBotControlRequest{ThreadId: threadID.String(), MemberId: memberID.String(), DomainId: 7},
			want: &dto.CompleteBotControlRequest{ThreadID: threadID, MemberID: memberID, DomainID: 7},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			manager := &completeRecorder{}
			srv := &ThreadManagementServer{threadManager: manager}

			_, err := srv.CompleteBotControl(context.Background(), tc.in)
			require.NoError(t, err)
			assert.Equal(t, tc.want, manager.got)
		})
	}
}

func TestCompleteBotControl_RejectsInvalidConversationID(t *testing.T) {
	t.Parallel()

	manager := &completeRecorder{}
	srv := &ThreadManagementServer{threadManager: manager}

	_, err := srv.CompleteBotControl(context.Background(), &impb.CompleteBotControlRequest{
		ThreadId: uuid.NewString(), MemberId: uuid.NewString(), DomainId: 7, ConversationId: "not-a-uuid",
	})
	assert.Equal(t, codes.InvalidArgument, errors.Code(err))
	assert.Nil(t, manager.got, "the request does not reach the service")
}
