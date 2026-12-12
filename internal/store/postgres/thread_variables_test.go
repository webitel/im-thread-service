package postgres

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/model"
)

func TestPrepareThreadVariablesSearchQuery(t *testing.T) {
	t.Parallel()

	thread := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	caller := uuid.MustParse("33333333-3333-3333-3333-333333333333")

	tests := []struct {
		name     string
		query    model.GetThreadVariablesQuery
		contains []string
		excludes []string
	}{
		{
			name:  "caller narrows to readable threads",
			query: model.GetThreadVariablesQuery{ThreadIDs: uuid.UUIDs{thread}, CallerID: caller},
			contains: []string{
				"im_thread.thread_dialog acl",
				"im_thread.thread_preview",
			},
		},
		{
			name:     "domain filter",
			query:    model.GetThreadVariablesQuery{ThreadIDs: uuid.UUIDs{thread}, DomainID: 1},
			contains: []string{"t.domain_id = $"},
			excludes: []string{"thread_dialog acl"},
		},
		{
			name:  "merges thread variables with the open conversation",
			query: model.GetThreadVariablesQuery{},
			contains: []string{
				"tv.conversation_id is null",
				"c.closed_at is null",
				"cv.conversation_id = c.id",
				`'{"scope":"conversation"}'`,
				"ORDER BY t.id",
			},
			excludes: []string{"thread_preview", "t.domain_id"},
		},
		{
			name:     "fields limit the columns",
			query:    model.GetThreadVariablesQuery{Fields: []string{"thread_id"}},
			contains: []string{"SELECT t.id as thread_id FROM"},
			excludes: []string{"as variables"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			sql, _ := prepareThreadVariablesSearchQuery(tt.query)

			for _, want := range tt.contains {
				assert.Contains(t, sql, want)
			}

			for _, unwanted := range tt.excludes {
				assert.NotContains(t, sql, unwanted)
			}
		})
	}
}

func TestVariablesTarget(t *testing.T) {
	t.Parallel()

	open := uuid.MustParse("22222222-2222-2222-2222-222222222222")

	tests := []struct {
		name     string
		scope    model.VariableScope
		openID   *uuid.UUID
		want     *uuid.UUID
		wantCode codes.Code
	}{
		{name: "unspecified goes to the open conversation", scope: model.VariableScopeUnspecified, openID: &open, want: &open},
		{name: "unspecified without a conversation goes to the thread", scope: model.VariableScopeUnspecified},
		{name: "conversation goes to the open conversation", scope: model.VariableScopeConversation, openID: &open, want: &open},
		{name: "conversation without one open fails", scope: model.VariableScopeConversation, wantCode: codes.FailedPrecondition},
		{name: "thread ignores the open conversation", scope: model.VariableScopeThread, openID: &open},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := variablesTarget(tt.scope, tt.openID, "test")
			if tt.wantCode != codes.OK {
				require.Error(t, err)
				assert.Equal(t, tt.wantCode, errors.Code(err))

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}
