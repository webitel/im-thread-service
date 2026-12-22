//go:build integration

package postgres

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/webitel/im-thread-service/internal/domain/model"
	queryobject "github.com/webitel/im-thread-service/internal/store/query_object"
)

// An absorbed message is shown in a thread the caller can open: a merge moves
// only the customer, operators stay members of the absorbed thread.
//
//	POSTGRES_DSN=postgres://... go test -tags=integration -run CallerSurvivor ./internal/store/postgres/ -count=1 -v
func TestThreadMerge_CallerSurvivor_Integration(t *testing.T) {
	tx := rolledBackTx(t)

	customer, firstOperator, leftOperator := uuid.New(), uuid.New(), uuid.New()
	middleOperator, formerOperator := uuid.New(), uuid.New()

	// first was absorbed into middle, middle into survivor.
	survivor := newITThread(t, tx, customer, formerOperator)
	middle := newITThread(t, tx, customer, middleOperator)
	first := newITThread(t, tx, customer, firstOperator, leftOperator, middleOperator, formerOperator)

	recordMerge(t, tx, first.id, middle.id)
	recordMerge(t, tx, middle.id, survivor.id)

	now := time.Now()
	past := [2]time.Time{now.Add(-3 * time.Hour), now.Add(-time.Hour)}

	message := messageAt(t, first, customer, now.Add(-2*time.Hour))

	memberBetween(t, first, customer, past)
	memberBetween(t, middle, customer, past)
	memberBetween(t, first, leftOperator, past)
	memberBetween(t, survivor, formerOperator, past)

	tests := []struct {
		name   string
		caller uuid.UUID
		want   *uuid.UUID
	}{
		{name: "customer gets the final survivor", caller: customer, want: &survivor.id},
		{name: "operator of the absorbed thread keeps it", caller: firstOperator},
		{name: "operator who left the absorbed thread keeps it", caller: leftOperator},
		{name: "operator of the middle thread gets it", caller: middleOperator, want: &middle.id},
		{name: "operator who left the survivor keeps the absorbed thread", caller: formerOperator},
	}

	for _, tt := range tests {
		// Sequential: the subtests share one transaction.
		t.Run(tt.name, func(t *testing.T) {
			messages, err := NewMessageHistoryStore(tx).Search(t.Context(), queryobject.NewMessageSearchQuery().
				WithFields([]string{"id", "thread_id"}).
				WithDomainIDFilter(int(itDomainID)).
				WithTypeFilter(int(model.MessageTypeText)).
				WithSurvivorThread().
				WithCallerScope(tt.caller))
			require.NoError(t, err)
			require.Len(t, messages, 1)

			assert.Equal(t, message, messages[0].ID)
			assert.Equal(t, first.id, messages[0].ThreadID)
			assert.Equal(t, tt.want, messages[0].SurvivorThreadID)
		})
	}
}
