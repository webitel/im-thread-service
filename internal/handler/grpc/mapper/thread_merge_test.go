package mapper

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	impb "github.com/webitel/im-thread-service/gen/go/thread/v1"
	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/service/dto"
)

func TestConvertMergeContactThreadsRequest(t *testing.T) {
	t.Parallel()

	source, target := uuid.New(), uuid.New()

	got, err := (&ThreadInConverter{}).ConvertMergeContactThreadsRequest(&impb.MergeContactThreadsRequest{
		DomainId: 7, SourceContactId: source.String(), TargetContactId: target.String(),
		SourceSub: "g", SourceIss: "im:app", TargetSub: "c", TargetIss: "idp", TargetName: "Jane", AppId: "app",
	})
	require.NoError(t, err)
	assert.Equal(t, &dto.MergeContactThreadsRequest{
		DomainID: 7, SourceContactID: source, TargetContactID: target,
		SourceSub: "g", SourceIss: "im:app", TargetSub: "c", TargetIss: "idp", TargetName: "Jane", AppID: "app",
	}, got)

	_, err = (&ThreadInConverter{}).ConvertMergeContactThreadsRequest(&impb.MergeContactThreadsRequest{SourceContactId: "x", TargetContactId: target.String()})
	assert.Equal(t, codes.InvalidArgument, errors.Code(err))
}

func TestConvertMergeContactThreadsResponse(t *testing.T) {
	t.Parallel()

	survivor, absorbed := uuid.New(), uuid.New()

	got := (&ThreadOutConverter{}).ConvertMergeContactThreadsResponse([]*model.ThreadMergeResult{
		{SurvivorThreadID: survivor, AbsorbedThreadIDs: []uuid.UUID{absorbed}},
		nil,
		{SurvivorThreadID: survivor, AlreadyDone: true},
	})

	require.Len(t, got.GetResults(), 2)
	assert.Equal(t, survivor.String(), got.GetResults()[0].GetSurvivorThreadId())
	assert.Equal(t, []string{absorbed.String()}, got.GetResults()[0].GetAbsorbedThreadIds())
	assert.False(t, got.GetResults()[0].GetAlreadyDone())
	assert.True(t, got.GetResults()[1].GetAlreadyDone())
	assert.Empty(t, got.GetResults()[1].GetAbsorbedThreadIds())
}

func TestMapHistoryMessage_OriginThreadID(t *testing.T) {
	t.Parallel()

	origin := uuid.New()

	own := mapHistoryMessage(&model.Message{ID: uuid.New(), ThreadID: uuid.New()}, uuid.Nil)
	assert.Empty(t, own.GetOriginThreadId())

	absorbed := mapHistoryMessage(&model.Message{ID: uuid.New(), ThreadID: origin, OriginThreadID: &origin}, uuid.Nil)
	assert.Equal(t, origin.String(), absorbed.GetOriginThreadId())
	assert.Equal(t, origin.String(), absorbed.GetThreadId())
}
