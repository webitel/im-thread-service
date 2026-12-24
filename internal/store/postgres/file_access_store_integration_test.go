//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/store"
)

//	POSTGRES_DSN=postgres://... go test -tags=integration -run FileAccess ./internal/store/postgres/ -count=1 -v

var itFileSeq int64 = 9_000_000_000_000

func itFileID() int64 {
	itFileSeq++

	return itFileSeq
}

func attachDocument(t *testing.T, tx pgx.Tx, messageID uuid.UUID, fileID int64) {
	t.Helper()

	_, err := tx.Exec(context.Background(),
		`insert into im_message.message_documents (message_id, file_id, name, mime, size) values ($1, $2, 'synthetic.html', 'text/html', 1)`,
		messageID, fileID)
	require.NoError(t, err)
}

func attachImage(t *testing.T, tx pgx.Tx, messageID uuid.UUID, fileID int64) {
	t.Helper()

	_, err := tx.Exec(context.Background(),
		`insert into im_message.message_images (message_id, file_id, mime) values ($1, $2, 'image/png')`,
		messageID, fileID)
	require.NoError(t, err)
}

func TestFileAccessStore_Find_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	s := NewFileAccessStore(tx)
	ctx := context.Background()

	customer, operator, stranger := uuid.New(), uuid.New(), uuid.New()
	th := newITThread(t, tx, customer, operator)

	docMsg, _ := th.message(t, model.MessageTypeText, customer, nil)
	docFile := itFileID()
	attachDocument(t, tx, docMsg, docFile)

	imgMsg, _ := th.message(t, model.MessageTypeText, operator, nil)
	imgFile := itFileID()
	attachImage(t, tx, imgMsg, imgFile)

	deletedMsg, _ := th.message(t, model.MessageTypeText, customer, nil)
	deletedFile := itFileID()
	attachDocument(t, tx, deletedMsg, deletedFile)
	_, err := tx.Exec(ctx, `update im_message.messages set deleted_at = now() where id = $1`, deletedMsg)
	require.NoError(t, err)

	unboundFile := itFileID()

	tests := []struct {
		name       string
		fileID     int64
		domainID   int32
		callerID   uuid.UUID
		systemCall bool
		want       uuid.UUID
	}{
		{name: "member reads document", fileID: docFile, domainID: itDomainID, callerID: customer, want: docMsg},
		{name: "member reads image", fileID: imgFile, domainID: itDomainID, callerID: customer, want: imgMsg},
		{name: "stranger denied", fileID: docFile, domainID: itDomainID, callerID: stranger},
		{name: "other domain denied", fileID: docFile, domainID: itDomainID - 1, callerID: customer},
		{name: "file not in any message", fileID: unboundFile, domainID: itDomainID, callerID: customer},
		{name: "deleted message denied", fileID: deletedFile, domainID: itDomainID, callerID: customer},
		{name: "system call reads any thread", fileID: docFile, domainID: itDomainID, callerID: stranger, systemCall: true, want: docMsg},
		{name: "system call still needs a message", fileID: unboundFile, domainID: itDomainID, systemCall: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := s.Find(ctx, tt.fileID, tt.domainID, tt.callerID, tt.systemCall)
			if tt.want == uuid.Nil {
				require.ErrorIs(t, err, store.ErrFileNotVisible)

				return
			}

			require.NoError(t, err)
			require.Equal(t, tt.want, got.MessageID)
			require.Equal(t, th.id, got.ThreadID)
		})
	}
}

func TestFileAccessStore_Find_LeftMember_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	s := NewFileAccessStore(tx)
	ctx := context.Background()

	customer, operator := uuid.New(), uuid.New()
	th := newITThread(t, tx, customer, operator)

	joined := time.Now().Add(-time.Hour)
	left := time.Now().Add(-30 * time.Minute)

	_, err := tx.Exec(ctx, `update im_thread.thread_dialog set created_at = $2, deleted_at = $3 where id = $1`,
		th.member[operator], joined, left)
	require.NoError(t, err)

	during, _ := th.message(t, model.MessageTypeText, customer, nil)
	duringFile := itFileID()
	attachDocument(t, tx, during, duringFile)

	after, _ := th.message(t, model.MessageTypeText, customer, nil)
	afterFile := itFileID()
	attachDocument(t, tx, after, afterFile)

	_, err = tx.Exec(ctx, `update im_message.messages set created_at = $2 where id = $1`, during, joined.Add(10*time.Minute))
	require.NoError(t, err)

	got, err := s.Find(ctx, duringFile, itDomainID, operator, false)
	require.NoError(t, err)
	require.Equal(t, during, got.MessageID)

	_, err = s.Find(ctx, afterFile, itDomainID, operator, false)
	require.ErrorIs(t, err, store.ErrFileNotVisible)
}

func TestFileAccessStore_Find_PreviewAndMerge_Integration(t *testing.T) {
	tx := rolledBackTx(t)
	s := NewFileAccessStore(tx)
	ctx := context.Background()

	customer, supervisor, oldContact := uuid.New(), uuid.New(), uuid.New()

	survivor := newITThread(t, tx, customer)
	absorbed := newITThread(t, tx, oldContact)

	absorbedMsg, _ := absorbed.message(t, model.MessageTypeText, oldContact, nil)
	absorbedFile := itFileID()
	attachDocument(t, tx, absorbedMsg, absorbedFile)

	_, err := s.Find(ctx, absorbedFile, itDomainID, customer, false)
	require.ErrorIs(t, err, store.ErrFileNotVisible)

	_, err = tx.Exec(ctx, `
		insert into im_thread.thread_merge (absorbed_thread_id, survivor_thread_id, domain_id, source_contact_id, target_contact_id)
		values ($1, $2, $3, $4, $5)`,
		absorbed.id, survivor.id, itDomainID, oldContact, customer)
	require.NoError(t, err)

	got, err := s.Find(ctx, absorbedFile, itDomainID, customer, false)
	require.NoError(t, err)
	require.Equal(t, absorbedMsg, got.MessageID)

	survivorMsg, _ := survivor.message(t, model.MessageTypeText, customer, nil)
	survivorFile := itFileID()
	attachImage(t, tx, survivorMsg, survivorFile)

	_, err = s.Find(ctx, survivorFile, itDomainID, supervisor, false)
	require.ErrorIs(t, err, store.ErrFileNotVisible)

	_, err = tx.Exec(ctx, `
		insert into im_thread.thread_preview (domain_id, thread_id, contact_id, initiator_id, expires_at)
		values ($1, $2, $3, $4, now() + interval '10 minutes')`,
		itDomainID, survivor.id, supervisor, customer)
	require.NoError(t, err)

	got, err = s.Find(ctx, survivorFile, itDomainID, supervisor, false)
	require.NoError(t, err)
	require.Equal(t, survivorMsg, got.MessageID)
}
