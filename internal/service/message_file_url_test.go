package service

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/service/dto"
)

func TestMessageService_RejectsFileURLScheme(t *testing.T) {
	t.Parallel()

	const fileURL = "javascript:void(0)"

	paths := map[string]func(t *testing.T, f *retryFixture) error{
		"document": func(t *testing.T, f *retryFixture) error {
			t.Helper()

			_, err := f.svc.SendDocument(t.Context(), &dto.SendDocumentRequest{
				From: f.sender, To: f.recipient, DomainID: 1,
				Document: dto.DocumentRequest{Documents: []*dto.Document{{Name: "x.pdf", URL: fileURL}}},
			})

			return err
		},
		"interactive document": func(t *testing.T, f *retryFixture) error {
			t.Helper()

			_, err := f.svc.SendInteractive(t.Context(), &model.Message{
				DomainID: 1, From: f.sender, SendTo: f.recipient, Interactive: &model.MessageInteractive{},
				Documents: []*model.MessageDocument{{URL: fileURL}},
			})

			return err
		},
		"interactive image": func(t *testing.T, f *retryFixture) error {
			t.Helper()

			_, err := f.svc.SendInteractive(t.Context(), &model.Message{
				DomainID: 1, From: f.sender, SendTo: f.recipient, Interactive: &model.MessageInteractive{},
				Images: []*model.MessageImage{{URL: fileURL}},
			})

			return err
		},
	}

	for name, send := range paths {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newRetryFixture()
			err := send(t, f)

			require.Equal(t, codes.InvalidArgument, errors.Code(err))
			require.NotContains(t, err.Error(), fileURL)
			f.requireNoSideEffects(t)
		})
	}
}

func TestUploadError_HidesStorageDetails(t *testing.T) {
	t.Parallel()

	tests := []struct {
		storage codes.Code
		want    codes.Code
	}{
		{codes.InvalidArgument, codes.InvalidArgument},
		{codes.FailedPrecondition, codes.InvalidArgument},
		{codes.Internal, codes.Internal},
		{codes.Unavailable, codes.Internal},
	}

	for _, tt := range tests {
		t.Run(tt.storage.String(), func(t *testing.T) {
			t.Parallel()

			err := uploadError("https://internal.example/x.pdf", status.Error(tt.storage, "storage-detail"))

			require.Equal(t, tt.want, errors.Code(err))
			require.NotContains(t, err.Error(), "storage-detail")
			require.NotContains(t, err.Error(), "internal.example")
			require.Contains(t, errors.Details(err), "storage-detail")
		})
	}
}
