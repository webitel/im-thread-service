package postgres

import (
	"context"

	"github.com/google/uuid"
	"github.com/huandu/go-sqlbuilder"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/im-thread-service/internal/domain/model"
	queryobject "github.com/webitel/im-thread-service/internal/store/query_object"
)

var threadVarsEntity = sqlbuilder.NewStruct(new(model.ThreadVariables)).For(sqlbuilder.PostgreSQL)

type threadVariablesStore struct {
	db Querier
}

func NewThreadVariablesStore(db Querier) *threadVariablesStore {
	return &threadVariablesStore{db: db}
}

func (s *threadVariablesStore) Set(ctx context.Context, cmd *model.SetThreadVariablesCommand) (*model.ThreadVariables, error) {
	const op = "postgres.thread_variables.set"

	threadID := cmd.Variables.ThreadID

	openID, err := s.openConversation(ctx, threadID, op)
	if err != nil {
		return nil, err
	}

	target, err := variablesTarget(cmd.Scope, openID, op)
	if err != nil {
		return nil, err
	}

	members, err := s.queryMembers(ctx, op, setVariablesQuery, pgx.NamedArgs{
		"ThreadID":       threadID,
		"ConversationID": target,
		"Variables":      cmd.Variables.Variables,
		"Member":         cmd.Member,
	})
	if err != nil {
		return nil, err
	}

	if members == nil {
		return nil, errors.Forbidden(
			"access variable setted by other user",
			errors.WithID(op),
			errors.WithValue("thread_id", threadID),
		)
	}

	return s.merged(ctx, op, threadID, openID, members)
}

const setVariablesQuery = `
	with members_list as (
		select array_agg(distinct member_id) as members
		from "im_thread"."thread_dialog"
		where thread_id = @ThreadID
			and deleted_at is null
	),
	upsert_action as (
		insert into "im_thread"."thread_variables" ("thread_id", "conversation_id", "variables")
		select
			@ThreadID,
			@ConversationID::uuid,
			coalesce((
				select jsonb_object_agg(key, value || jsonb_build_object('set_at', now()))
				from jsonb_each(@Variables::jsonb)
			), '{}'::jsonb)
		where exists (
			select 1 from members_list m where @Member = any(m.members)
		)
		on conflict ("thread_id", "conversation_id") do update
		set variables = thread_variables.variables || excluded.variables
		where not exists (
			select 1
			from jsonb_each(thread_variables.variables) as t(key, val)
			inner join jsonb_each(excluded.variables) as e(k, v) on t.key = e.k
			where t.val->>'set_by' is not null
				and t.val->>'set_by' <> e.v->>'set_by'
		)
		returning thread_id
	)
	select ml.members as thread_members
	from upsert_action ua
	cross join members_list ml
`

func (s *threadVariablesStore) Flush(ctx context.Context, cmd model.FlushVariablesCommand) (*model.ThreadVariables, error) {
	const op = "postgres.thread_variables.flush"

	openID, err := s.openConversation(ctx, cmd.ThreadID, op)
	if err != nil {
		return nil, err
	}

	target, err := variablesTarget(cmd.Scope, openID, op)
	if err != nil {
		return nil, err
	}

	members, err := s.queryMembers(ctx, op, flushVariablesQuery, pgx.NamedArgs{
		"ThreadID":       cmd.ThreadID,
		"ConversationID": target,
		"WithThread":     cmd.Scope == model.VariableScopeUnspecified,
		"Member":         cmd.Member,
		"Keys":           pgtype.FlatArray[string](cmd.Keys),
	})
	if err != nil {
		return nil, err
	}

	if members == nil {
		return nil, errors.Forbidden(
			"flushing without being thread member",
			errors.WithID(op),
			errors.WithValue("member_id", cmd.Member),
		)
	}

	return s.merged(ctx, op, cmd.ThreadID, openID, members)
}

const flushVariablesQuery = `
	with members_list as (
		select array_agg(distinct td.member_id) as members
		from im_thread.thread_dialog td
		where td.thread_id = @ThreadID
			and td.deleted_at is null
	),
	flushed as (
		update im_thread.thread_variables tv
		set variables = (
			select coalesce(jsonb_object_agg(t.key, t.val), '{}'::jsonb)
			from jsonb_each(tv.variables) as t(key, val)
			where not (
				(@Keys::text[] is null or t.key = any(@Keys::text[]))
					and (t.val ->> 'set_by')::uuid = @Member
			)
		)
		where tv.thread_id = @ThreadID
			and (
				tv.conversation_id is not distinct from @ConversationID::uuid
				or (@WithThread::bool and tv.conversation_id is null)
			)
			and exists (select 1 from members_list m where @Member = any(m.members))
		returning tv.thread_id
	)
	select ml.members as thread_members
	from members_list ml
	where @Member = any(ml.members)
`

func (s *threadVariablesStore) Locate(ctx context.Context, query model.LocateThreadVariablesQuery) (*model.ThreadVariables, error) {
	const op = "postgres.thread_variables.locate"

	vars, err := s.queryVariables(ctx, op, locateVariablesQuery, pgx.NamedArgs{
		"ThreadID":       query.ThreadID,
		"ConversationID": query.ConversationID,
		"DomainID":       query.DomainID,
	})
	if err != nil || len(vars) == 0 {
		return nil, err
	}

	if query.ConversationID != nil && vars[0].ConversationID == nil {
		return nil, errors.NotFound(
			"conversation not found in thread",
			errors.WithID(op),
			errors.WithValue("conversation_id", query.ConversationID.String()),
		)
	}

	return vars[0], nil
}

var locateVariablesQuery = `
	select
		t.id as thread_id,
		c.id as conversation_id,
		` + queryobject.MergedVariablesExpr("tv", "cv") + ` as variables
	from im_thread.thread t
	left join im_thread.conversation c
		on c.thread_id = t.id
		and (
			(@ConversationID::uuid is null and c.closed_at is null)
			or c.id = @ConversationID::uuid
		)
	left join im_thread.thread_variables tv
		on tv.thread_id = t.id and tv.conversation_id is null
	left join im_thread.thread_variables cv
		on cv.thread_id = t.id and cv.conversation_id = c.id
	where t.id = @ThreadID
		and (@DomainID::int <= 0 or t.domain_id = @DomainID::int)
`

func (s *threadVariablesStore) Search(ctx context.Context, query model.GetThreadVariablesQuery) (model.Page[*model.ThreadVariables], error) {
	const op = "postgres.thread_variables.search"

	sql, args := prepareThreadVariablesSearchQuery(query)

	vars, err := s.queryVariables(ctx, op, sql, args...)
	if err != nil {
		return model.Page[*model.ThreadVariables]{}, err
	}

	return buildPage(vars, query.Limit), nil
}

var searchVariablesColumns = map[string]string{
	"thread_id":       "t.id as thread_id",
	"conversation_id": "c.id as conversation_id",
	"variables":       queryobject.MergedVariablesExpr("tv", "cv") + " as variables",
}

func prepareThreadVariablesSearchQuery(query model.GetThreadVariablesQuery) (string, []any) {
	cols := make([]string, 0, len(searchVariablesColumns))

	for _, field := range performColumnsValidation(query.Fields, threadVarsEntity) {
		if col, ok := searchVariablesColumns[field]; ok {
			cols = append(cols, col)
		}
	}

	sb := sqlbuilder.PostgreSQL.NewSelectBuilder()
	sb.Select(cols...).
		From("im_thread.thread t").
		JoinWithOption(sqlbuilder.LeftJoin, "im_thread.conversation c", "c.thread_id = t.id", "c.closed_at is null").
		JoinWithOption(sqlbuilder.LeftJoin, "im_thread.thread_variables tv", "tv.thread_id = t.id", "tv.conversation_id is null").
		JoinWithOption(sqlbuilder.LeftJoin, "im_thread.thread_variables cv", "cv.thread_id = t.id", "cv.conversation_id = c.id").
		Where("exists (select 1 from im_thread.thread_variables x where x.thread_id = t.id and (x.conversation_id is null or x.conversation_id = c.id))").
		OrderBy("t.id")

	applyLimit(sb, query.Limit)
	applyOffset(sb, query.Page, query.Limit)

	if len(query.ThreadIDs) > 0 {
		sb.Where(sb.Any("t.id", "=", query.ThreadIDs))
	}

	if query.DomainID > 0 {
		sb.Where(sb.Equal("t.domain_id", query.DomainID))
	}

	if query.CallerID != uuid.Nil {
		c := sb.Var(query.CallerID)
		sb.Where("t.id in (select acl.thread_id from im_thread.thread_dialog acl where acl.member_id = " + c + " and acl.deleted_at is null union select pv.thread_id from im_thread.thread_preview pv where pv.contact_id = " + c + " and pv.revoked_at is null and pv.expires_at > now())")
	}

	return sb.Build()
}

func (s *threadVariablesStore) openConversation(ctx context.Context, threadID uuid.UUID, op string) (*uuid.UUID, error) {
	const query = `
		select (
			select id
			from im_thread.conversation
			where thread_id = @ThreadID and closed_at is null
		)`

	var id *uuid.UUID
	if err := s.db.QueryRow(ctx, query, pgx.NamedArgs{"ThreadID": threadID}).Scan(&id); err != nil {
		return nil, errors.Internal("query open conversation", errors.WithCause(err), errors.WithID(op))
	}

	return id, nil
}

func variablesTarget(scope model.VariableScope, openID *uuid.UUID, op string) (*uuid.UUID, error) {
	switch scope {
	case model.VariableScopeThread:
		return nil, nil //nolint:nilnil // a nil target is the thread's own row
	case model.VariableScopeConversation:
		if openID == nil {
			return nil, errors.New("thread has no open conversation", errors.WithCode(codes.FailedPrecondition), errors.WithID(op))
		}

		return openID, nil
	case model.VariableScopeUnspecified:
		return openID, nil
	default:
		return openID, nil
	}
}

func (s *threadVariablesStore) merged(ctx context.Context, op string, threadID uuid.UUID, openID *uuid.UUID, members []uuid.UUID) (*model.ThreadVariables, error) {
	vars, err := s.queryVariables(ctx, op, locateVariablesQuery, pgx.NamedArgs{
		"ThreadID":       threadID,
		"ConversationID": openID,
		"DomainID":       0,
	})
	if err != nil {
		return nil, err
	}

	if len(vars) == 0 {
		return nil, errors.NotFound("thread not found", errors.WithID(op), errors.WithValue("thread_id", threadID))
	}

	vars[0].ThreadMembers = members

	return vars[0], nil
}

func (s *threadVariablesStore) queryMembers(ctx context.Context, op, query string, args pgx.NamedArgs) ([]uuid.UUID, error) {
	rows, err := s.db.Query(ctx, query, args)
	if err != nil {
		return nil, errors.Internal("query thread variables", errors.WithCause(err), errors.WithID(op))
	}

	members, err := pgx.CollectRows(rows, pgx.RowTo[[]uuid.UUID])
	if err != nil {
		return nil, errors.Internal("collect thread variables", errors.WithCause(err), errors.WithID(op))
	}

	if len(members) == 0 {
		return nil, nil
	}

	return members[0], nil
}

func (s *threadVariablesStore) queryVariables(ctx context.Context, op, query string, args ...any) ([]*model.ThreadVariables, error) {
	rows, err := s.db.Query(ctx, query, args...)
	if err != nil {
		return nil, errors.Internal("query thread variables", errors.WithCause(err), errors.WithID(op))
	}

	vars, err := pgx.CollectRows(rows, pgx.RowToAddrOfStructByNameLax[model.ThreadVariables])
	if err != nil {
		return nil, errors.Internal("collect thread variables", errors.WithCause(err), errors.WithID(op))
	}

	return vars, nil
}
