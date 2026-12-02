//go:build integration

package migrate

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"io"
	"log/slog"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/webitel/im-thread-service/config"
)

// Integration tests for the migrate command against real PostgreSQL (18+:
// migrations call uuidv7()). Every test creates its own throwaway database and
// drops it afterwards, so the server in POSTGRES_DSN is left untouched; the
// role needs CREATEDB.
//
//	POSTGRES_DSN=postgres://... go test -tags=integration ./cmd/migrate/ -count=1 -v

const (
	// internalColumnVersion adds im_message.messages.internal.
	internalColumnVersion int64 = 20260812145000
	// lastVersionWithoutInternal is the newest migration that runs before it.
	lastVersionWithoutInternal int64 = 20260812140000
	// firstInternalViewVersion is the first migration whose v_messages selects m.internal.
	firstInternalViewVersion int64 = 20260812150000
	// outOfTreeInternalVersion added the column on databases that ran an
	// unmerged branch; such databases still carry its version row.
	outOfTreeInternalVersion int64 = 20260805150000

	itDomainID = 2147480001

	sqlStateUndefinedColumn  = "42703"
	sqlStateLockNotAvailable = "55P03" // lock_timeout expired
)

// TestMigrate_EmptyDatabase: a new database migrates to the end and a second
// run applies nothing.
func TestMigrate_EmptyDatabase(t *testing.T) {
	db, dsn := tempDatabase(t)

	require.NoError(t, runMigrate(t, dsn))
	assertInternalColumn(t, db)
	assert.Empty(t, pendingVersions(t, db))

	applied := versionRows(t, db)

	require.NoError(t, runMigrate(t, dsn))
	assert.Equal(t, applied, versionRows(t, db), "second run records no migration")
}

// TestMigrate_ResumesAfterInternalColumnFailure: a database migrated by a build
// without the column stopped at the first view that reads it; the migrate
// command now finishes it.
func TestMigrate_ResumesAfterInternalColumnFailure(t *testing.T) {
	db, dsn := tempDatabase(t)

	_, err := newTestProvider(t, db, goose.WithExcludeVersions([]int64{internalColumnVersion})).Up(context.Background())
	require.Error(t, err)
	assertSQLState(t, err, sqlStateUndefinedColumn)
	assert.Contains(t, pendingVersions(t, db), firstInternalViewVersion, "failed migration is not recorded")

	require.NoError(t, runMigrate(t, dsn))
	assertInternalColumn(t, db)
	assert.Empty(t, pendingVersions(t, db))
}

// TestMigrate_AddColumnFailsFastWhenMessagesLocked: when the column has to be
// added and a long transaction holds messages, the migration gives up after
// lock_timeout instead of queueing every reader and writer behind it, and a
// re-run succeeds once the lock is gone.
func TestMigrate_AddColumnFailsFastWhenMessagesLocked(t *testing.T) {
	ctx := context.Background()
	db, dsn := tempDatabase(t)

	_, err := newTestProvider(t, db).UpTo(ctx, lastVersionWithoutInternal)
	require.NoError(t, err)

	release := lockMessages(t, dsn)

	start := time.Now()
	err = runMigrate(t, dsn)
	elapsed := time.Since(start)

	require.Error(t, err)
	assertSQLState(t, err, sqlStateLockNotAvailable)
	assert.Less(t, elapsed, 15*time.Second, "gives up instead of waiting for the lock")

	pending := pendingVersions(t, db)
	require.NotEmpty(t, pending)
	assert.Equal(t, internalColumnVersion, pending[0], "the failed migration is not recorded")

	release()

	require.NoError(t, runMigrate(t, dsn))
	assertInternalColumn(t, db)
	assert.Empty(t, pendingVersions(t, db))
}

// TestMigrate_ColumnAlreadyPresent: a database that got the column from the
// out-of-tree migration and applied everything else (the shared dev database)
// applies the new version out of order: no lock taken on messages, no table
// rewrite, existing values kept.
func TestMigrate_ColumnAlreadyPresent(t *testing.T) {
	ctx := context.Background()
	db, dsn := tempDatabase(t)

	p := newTestProvider(t, db, goose.WithExcludeVersions([]int64{internalColumnVersion}))
	_, err := p.UpTo(ctx, lastVersionWithoutInternal)
	require.NoError(t, err)

	_, err = db.ExecContext(ctx, `alter table im_message.messages add column internal boolean not null default false`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `insert into im_thread_schema_version (version_id, is_applied) values ($1, true)`, outOfTreeInternalVersion)
	require.NoError(t, err)

	_, err = p.Up(ctx)
	require.NoError(t, err)

	threadID, messageID := uuid.New(), uuid.New()
	_, err = db.ExecContext(ctx, `insert into im_thread.thread (id, domain_id, kind) values ($1, $2, 0)`, threadID, itDomainID)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `
		insert into im_message.messages (id, domain_id, thread_id, sender_id, type, body, internal)
		values ($1, $2, $3, $4, 1, 'synthetic', true)`, messageID, itDomainID, threadID, uuid.New())
	require.NoError(t, err)

	require.Equal(t, []int64{internalColumnVersion}, pendingVersions(t, db))

	before := messagesStorage(t, db, messageID)

	// A long transaction on messages must not block the no-op.
	release := lockMessages(t, dsn)
	err = runMigrate(t, dsn)

	release()
	require.NoError(t, err)

	assert.Empty(t, pendingVersions(t, db))
	assertInternalColumn(t, db)
	assert.Equal(t, before, messagesStorage(t, db, messageID), "table not rewritten, row untouched")

	var internal bool
	require.NoError(t, db.QueryRowContext(ctx, `select internal from im_thread.v_messages where id = $1`, messageID).Scan(&internal))
	assert.True(t, internal, "existing value survives the migration")
}

// assertSQLState checks the PostgreSQL error code, which unlike the message
// does not depend on the server's lc_messages.
func assertSQLState(t *testing.T, err error, code string) {
	t.Helper()

	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr)
	assert.Equal(t, code, pgErr.Code, pgErr.Message)
}

// runMigrate runs the migrate command's own code path against dsn.
func runMigrate(t *testing.T, dsn string) error {
	t.Helper()

	cfg := &config.Config{}
	cfg.Postgres.DSN = dsn

	return NewMigrator(cfg, slog.New(slog.NewTextHandler(io.Discard, nil))).Run(context.Background())
}

func newTestProvider(t *testing.T, db *sql.DB, opts ...goose.ProviderOption) *goose.Provider {
	t.Helper()

	p, err := newProvider(db, opts...)
	require.NoError(t, err)

	return p
}

func pendingVersions(t *testing.T, db *sql.DB) []int64 {
	t.Helper()

	statuses, err := newTestProvider(t, db).Status(context.Background())
	require.NoError(t, err)

	var pending []int64

	for _, s := range statuses {
		if s.State == goose.StatePending {
			pending = append(pending, s.Source.Version)
		}
	}

	return pending
}

func versionRows(t *testing.T, db *sql.DB) int {
	t.Helper()

	var n int
	require.NoError(t, db.QueryRowContext(context.Background(), `select count(*) from im_thread_schema_version`).Scan(&n))

	return n
}

// messagesStorage identifies the table's data file and the row version: a
// table rewrite changes the first, an update of the row the second.
func messagesStorage(t *testing.T, db *sql.DB, messageID uuid.UUID) [2]string {
	t.Helper()

	var filenode, xmin string

	err := db.QueryRowContext(context.Background(), `
		select pg_relation_filenode('im_message.messages')::text, xmin::text
		from im_message.messages where id = $1`, messageID).Scan(&filenode, &xmin)
	require.NoError(t, err)

	return [2]string{filenode, xmin}
}

// lockMessages holds ACCESS SHARE on im_message.messages in an open
// transaction, as any long reader would, until the returned func is called.
func lockMessages(t *testing.T, dsn string) func() {
	t.Helper()

	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)

	tx, err := conn.Begin(ctx)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `lock table im_message.messages in access share mode`)
	require.NoError(t, err)

	released := false
	release := func() {
		if released {
			return
		}

		released = true

		_ = tx.Rollback(ctx)
		_ = conn.Close(ctx)
	}
	t.Cleanup(release)

	return release
}

func assertInternalColumn(t *testing.T, db *sql.DB) {
	t.Helper()

	ctx := context.Background()

	var dataType, nullable, def string

	err := db.QueryRowContext(ctx, `
		select data_type, is_nullable, column_default
		from information_schema.columns
		where table_schema = 'im_message' and table_name = 'messages' and column_name = 'internal'`).
		Scan(&dataType, &nullable, &def)
	require.NoError(t, err, "im_message.messages.internal exists")
	assert.Equal(t, "boolean", dataType)
	assert.Equal(t, "NO", nullable)
	assert.Equal(t, "false", def)

	var viewHasColumn bool

	err = db.QueryRowContext(ctx, `
		select exists (
			select 1 from information_schema.columns
			where table_schema = 'im_thread' and table_name = 'v_messages' and column_name = 'internal')`).
		Scan(&viewHasColumn)
	require.NoError(t, err)
	assert.True(t, viewHasColumn, "v_messages exposes internal")
}

// tempDatabase creates an empty database on the POSTGRES_DSN server, drops it
// when the test ends and returns a handle and DSN for it. Skips when
// POSTGRES_DSN is unset.
func tempDatabase(t *testing.T) (*sql.DB, string) {
	t.Helper()

	adminDSN := os.Getenv("POSTGRES_DSN")
	if adminDSN == "" {
		t.Skip("POSTGRES_DSN not set; skipping migrate integration test")
	}

	u, err := url.Parse(adminDSN)
	require.NoError(t, err)
	require.Contains(t, []string{"postgres", "postgresql"}, u.Scheme, "POSTGRES_DSN must be a postgres:// URL")

	suffix := make([]byte, 6)
	_, err = rand.Read(suffix)
	require.NoError(t, err)

	name := "im_thread_migrate_it_" + hex.EncodeToString(suffix)

	// The database in the path is the only one this test may touch: query
	// parameters would override it.
	q := u.Query()
	q.Del("dbname")
	q.Del("database")
	u.RawQuery = q.Encode()
	u.Path = "/" + name
	dsn := u.String()

	cfg, err := pgx.ParseConfig(dsn)
	require.NoError(t, err)
	require.Equal(t, name, cfg.Database)

	ctx := context.Background()
	admin, err := pgx.Connect(ctx, adminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { _ = admin.Close(context.Background()) })

	ident := pgx.Identifier{name}.Sanitize()
	_, err = admin.Exec(ctx, "create database "+ident)
	require.NoError(t, err)
	// Registered after admin's Close, so it runs first.
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "drop database if exists "+ident+" with (force)"); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}
	})

	db := stdlib.OpenDB(*cfg)

	t.Cleanup(func() { _ = db.Close() })

	return db, dsn
}
