package service

import (
	"context"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/service/dto"
	queryobject "github.com/webitel/im-thread-service/internal/store/query_object"
)

func TestSearch_SystemCall_Scope(t *testing.T) {
	t.Parallel()

	selfID := uuid.New()
	peerID := uuid.New()

	tests := []struct {
		name          string
		in            *dto.ThreadSearchRequest
		wantErr       bool
		wantSelfScope bool
	}{
		{
			name:          "member search is limited to the caller",
			in:            &dto.ThreadSearchRequest{DomainIDs: []int{1}, SelfID: selfID},
			wantSelfScope: true,
		},
		{
			name:          "system search is not limited to the caller",
			in:            &dto.ThreadSearchRequest{DomainIDs: []int{1}, SelfID: selfID, SystemCall: true},
			wantSelfScope: false,
		},
		{
			name:          "system search by contact is not limited to the caller",
			in:            &dto.ThreadSearchRequest{DomainIDs: []int{1}, SelfID: selfID, ContactIDs: uuid.UUIDs{peerID}, SystemCall: true},
			wantSelfScope: false,
		},
		{
			name:          "system search by participant is not limited to the caller",
			in:            &dto.ThreadSearchRequest{DomainIDs: []int{1}, SelfID: selfID, Participants: []dto.ContactIdentity{{Iss: "portal", Sub: "sub-1"}}, SystemCall: true},
			wantSelfScope: false,
		},
		{
			name:    "system search without domain is rejected",
			in:      &dto.ThreadSearchRequest{SelfID: selfID, SystemCall: true},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			threads := &fakeThreadStore{}
			svc := &ThreadManagementService{
				uow:      fakeUnitOfWork{threadStore: threads},
				tagHooks: &fakeTagHooks{},
				logger:   slog.Default(),
			}

			_, err := svc.Search(context.Background(), tt.in)
			if tt.wantErr {
				require.Error(t, err)
				require.Nil(t, threads.lastQueryObject)

				return
			}

			require.NoError(t, err)
			require.NotNil(t, threads.lastQueryObject)

			sql, args, err := threads.lastQueryObject.ToSQL()
			require.NoError(t, err)

			if tt.wantSelfScope {
				require.Contains(t, args, selfID)
				require.NotContains(t, sql, "ORDER BY d.is_bot DESC")
			} else {
				require.NotContains(t, args, selfID)
				require.Contains(t, sql, "ORDER BY d.is_bot DESC")
			}
		})
	}
}

func TestSearch_Cursor(t *testing.T) {
	t.Parallel()

	selfID := uuid.New()
	key := "k"

	encode := func(t *testing.T, c queryobject.ThreadCursor) string {
		t.Helper()

		raw, err := queryobject.EncodeThreadCursor(c)
		require.NoError(t, err)

		return raw
	}

	threads := func(n int) []*model.Thread {
		out := make([]*model.Thread, n)
		for i := range out {
			out[i] = &model.Thread{ID: uuid.New(), SortKey: &key}
		}

		return out
	}

	t.Run("first page returns a cursor from the last kept thread", func(t *testing.T) {
		t.Parallel()

		rows := threads(3)
		svc := &ThreadManagementService{uow: fakeUnitOfWork{threadStore: &fakeThreadStore{searchResult: rows}}, tagHooks: &fakeTagHooks{}, logger: slog.Default()}

		page, err := svc.Search(context.Background(), &dto.ThreadSearchRequest{DomainIDs: []int{1}, SelfID: selfID, Size: 2})
		require.NoError(t, err)
		require.True(t, page.HasNext)
		require.Len(t, page.Items, 2)

		cur, err := queryobject.DecodeThreadCursor(page.NextCursor)
		require.NoError(t, err)
		require.Equal(t, queryobject.ThreadCursor{Sort: queryobject.DefaultThreadSort, Key: &key, ID: rows[1].ID}, *cur)
	})

	t.Run("last page has no cursor", func(t *testing.T) {
		t.Parallel()

		svc := &ThreadManagementService{uow: fakeUnitOfWork{threadStore: &fakeThreadStore{searchResult: threads(2)}}, tagHooks: &fakeTagHooks{}, logger: slog.Default()}

		page, err := svc.Search(context.Background(), &dto.ThreadSearchRequest{DomainIDs: []int{1}, SelfID: selfID, Size: 2})
		require.NoError(t, err)
		require.False(t, page.HasNext)
		require.Empty(t, page.NextCursor)
	})

	t.Run("cursor replaces the page offset", func(t *testing.T) {
		t.Parallel()

		store := &fakeThreadStore{}
		svc := &ThreadManagementService{uow: fakeUnitOfWork{threadStore: store}, tagHooks: &fakeTagHooks{}, logger: slog.Default()}

		_, err := svc.Search(context.Background(), &dto.ThreadSearchRequest{
			DomainIDs: []int{1}, SelfID: selfID, Size: 2, Page: 3,
			Cursor: encode(t, queryobject.ThreadCursor{Sort: "+created_at", Key: &key, ID: uuid.New()}),
			Sort:   "+created_at",
		})
		require.NoError(t, err)

		sql, _, err := store.lastQueryObject.ToSQL()
		require.NoError(t, err)
		require.NotContains(t, sql, "OFFSET")
		require.Contains(t, sql, "t.created_at>cast(")
	})

	t.Run("page without cursor keeps the offset", func(t *testing.T) {
		t.Parallel()

		store := &fakeThreadStore{}
		svc := &ThreadManagementService{uow: fakeUnitOfWork{threadStore: store}, tagHooks: &fakeTagHooks{}, logger: slog.Default()}

		_, err := svc.Search(context.Background(), &dto.ThreadSearchRequest{DomainIDs: []int{1}, SelfID: selfID, Size: 2, Page: 3})
		require.NoError(t, err)

		sql, _, err := store.lastQueryObject.ToSQL()
		require.NoError(t, err)
		require.Contains(t, sql, "OFFSET 4")
	})

	for name, in := range map[string]*dto.ThreadSearchRequest{
		"cursor for another sort": {
			DomainIDs: []int{1}, SelfID: selfID, Sort: "-created_at",
			Cursor: encode(t, queryobject.ThreadCursor{Sort: "+created_at", Key: &key, ID: uuid.New()}),
		},
		"malformed cursor": {DomainIDs: []int{1}, SelfID: selfID, Cursor: "%%%"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			store := &fakeThreadStore{}
			svc := &ThreadManagementService{uow: fakeUnitOfWork{threadStore: store}, tagHooks: &fakeTagHooks{}, logger: slog.Default()}

			_, err := svc.Search(context.Background(), in)
			require.Error(t, err)
			require.Equal(t, codes.InvalidArgument, errors.Code(err))
			require.Nil(t, store.lastQueryObject)
		})
	}
}
