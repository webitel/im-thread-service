package queryobject

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/Masterminds/squirrel"
	"github.com/google/uuid"

	"github.com/webitel/im-thread-service/internal/domain/model"
	"github.com/webitel/im-thread-service/internal/service/dto"
)

const (
	threadAlias                   string = "t"
	threadThreadDialogAlias       string = "td"
	threadDirectSettingsAlias     string = "ds"
	threadMembersFullLateralAlias string = "m"
	threadSourceViaAlias          string = "srcv"
	threadSourceRefAlias          string = "src"
	threadQueueRefAlias           string = "qr"
	threadQueueOwnerDialogAlias   string = "qtd"
	threadCounterpartAlias        string = "cp"
	threadLastContentMsgAlias     string = "lcm"

	// webitelIssuer is the contact issuer of Webitel operators (internal users).
	webitelIssuer string = "webitel"
	// systemMessageType is model.MessageTypeSystem as stored in messages.type.
	systemMessageType = int(model.MessageTypeSystem)
)

const (
	threadLinkThreadDialog = 1 << iota
	threadLinkDirectSettings
	threadLinkMembersLateral
	threadLinkFullMembersLateral
	threadLinkLastMessageLateral
	threadLinkVariables
	threadLinkSource
	threadLinkQueue
	threadLinkCounterpart
	threadLinkLastContentMessageLateral
)

// sourceSelectExpr renders the source column; it needs the joins from sourceJoinClauses.
const sourceSelectExpr = "case when srcv.gate_id is null then null else jsonb_build_object('id', srcv.gate_id, 'name', coalesce(src.name, ''), 'type', coalesce(src.type, '')) end as source"

var variablesBuild = `
	case when v.thread_id is null and vc.thread_id is null
		then null
	else jsonb_build_object(
		'thread_id', t.id,
		'conversation_id', voc.id,
		'variables', ` + MergedVariablesExpr("v", "vc") + `
	) end as variables
`

type threadQueryObject struct {
	*baseQueryObject[*threadQueryObject]

	mustIncludeComputedSubject bool
	// selfScoped is true when the query is bound to one caller's own thread_dialog row (td).
	selfScoped bool
	// queueOwnerID resolves queue from this contact's thread_dialog row without
	// filtering threads by it (Get with caller_id).
	queueOwnerID uuid.UUID
	// callerID is the searching contact; joined_at and counterpart logic are relative to it.
	callerID uuid.UUID
	keyset   *threadKeyset
}

func NewThreadQueryObject() *threadQueryObject {
	from := fmt.Sprintf("%s %s", ThreadTable, threadAlias)

	queryObj := new(threadQueryObject)
	queryObj.baseQueryObject = newBaseQueryObject(from, queryObj)

	return queryObj
}

func (q *threadQueryObject) DefaultFields() []string {
	fields := []string{
		"id", "domain_id", "created_at", "updated_at",
		"kind", "owner", "subject", "description", "members", "bot_controller_id", "owner_bot_id",
		"crm_contact_id",
	}

	// source is part of every thread (the gateway resolves the thread channel from it);
	// queue is per-caller and search-only, other callers (Get, bot control) do not get it by default.
	fields = append(fields, "source")
	if q.selfScoped {
		fields = append(fields, "queue")
	}

	return fields
}

func (q *threadQueryObject) FieldsMetadata() map[string]fieldMetadata {
	var (
		resolveSubjectJoin = func() int {
			if q.mustIncludeComputedSubject {
				return threadLinkDirectSettings
			}

			return 0
		}

		resolveQueueJoin = func() int {
			if q.queueScoped() {
				return threadLinkQueue
			}

			return 0
		}

		resolveQueueFieldExpression = func() string {
			if !q.queueScoped() {
				return "null::jsonb as queue"
			}

			return fmt.Sprintf(`
				case when %[1]s.queue_id is null then null
				else jsonb_build_object('id', %[1]s.queue_id, 'name', %[1]s.name) end as queue
			`, threadQueueRefAlias)
		}

		resolveJoinedAtJoin = func() int {
			if q.selfScoped {
				return threadLinkThreadDialog
			}

			return 0
		}

		resolveJoinedAtExpression = func() string {
			switch {
			case q.callerID == uuid.Nil:
				return "null::timestamptz"
			case q.selfScoped:
				return threadThreadDialogAlias + ".created_at"
			default:
				return q.callerJoinedAtSubquery()
			}
		}

		resolveCounterpartNameExpression = func() string {
			if q.callerID == uuid.Nil {
				return "null::text"
			}

			return threadCounterpartAlias + ".name"
		}

		resolveCounterpartNameJoin = func() int {
			if q.callerID == uuid.Nil {
				return 0
			}

			return threadLinkCounterpart
		}

		resolveQueueSortExpression = func() string {
			if !q.queueScoped() {
				return "null::text"
			}

			return threadQueueRefAlias + ".name"
		}

		resolveSubjectFieldExpression = func() string {
			if !q.mustIncludeComputedSubject {
				return fmt.Sprintf("%s.subject as subject", threadAlias)
			}

			return fmt.Sprintf(`
				coalesce(case
					when %s.kind = %d then %s.title
					else %s.subject
				end, '') as subject
			`, threadAlias, model.ThreadDirect, threadDirectSettingsAlias, threadAlias)
		}
	)

	return map[string]fieldMetadata{
		"id": {
			sqlExpr:      "t.id",
			aliasedExpr:  "t.id as id",
			requiresJoin: 0,
			sortable:     true,
			filterExpr:   "t.id",
			keyType:      "uuid",
		},
		"domain_id": {
			sqlExpr:      "t.domain_id",
			aliasedExpr:  "t.domain_id as domain_id",
			requiresJoin: 0,
			sortable:     true,
			filterExpr:   "t.domain_id",
			keyType:      "bigint",
		},
		"created_at": {
			sqlExpr:      "t.created_at",
			aliasedExpr:  "t.created_at as created_at",
			requiresJoin: 0,
			sortable:     true,
			filterExpr:   "t.created_at",
			keyType:      "timestamptz",
		},
		"updated_at": {
			sqlExpr:      "t.updated_at",
			aliasedExpr:  "t.updated_at as updated_at",
			requiresJoin: 0,
			sortable:     true,
			filterExpr:   "t.updated_at",
			keyType:      "timestamptz",
		},
		"kind": {
			sqlExpr:      "t.kind",
			aliasedExpr:  "t.kind as kind",
			requiresJoin: 0,
			sortable:     true,
			filterExpr:   "t.kind",
			keyType:      "smallint",
		},
		"owner": {
			sqlExpr:      "t.owner",
			aliasedExpr:  "t.owner as owner",
			requiresJoin: 0,
			sortable:     true,
			filterExpr:   "t.owner",
			keyType:      "uuid",
		},
		"subject": {
			sqlExpr:      "t.subject",
			aliasedExpr:  resolveSubjectFieldExpression(),
			requiresJoin: resolveSubjectJoin(),
			sortable:     true,
			filterExpr:   "t.subject",
			keyType:      "text",
		},
		"description": {
			sqlExpr:      "t.description",
			aliasedExpr:  "t.description as description",
			requiresJoin: 0,
			sortable:     true,
			filterExpr:   "t.description",
			keyType:      "text",
		},
		"members": {
			sqlExpr:      "m.members_data",
			aliasedExpr:  "coalesce(m.members_data, '[]'::jsonb) as members",
			requiresJoin: threadLinkFullMembersLateral,
			sortable:     false,
			filterExpr:   "m.members_data",
		},
		"last_msg": {
			sqlExpr:      "msg.last_msg as last_msg",
			aliasedExpr:  "msg.last_msg as last_msg",
			requiresJoin: threadLinkLastMessageLateral,
			sortable:     false,
			filterExpr:   "",
		},
		"last_content_msg": {
			sqlExpr:      threadLastContentMsgAlias + ".last_content_msg",
			aliasedExpr:  threadLastContentMsgAlias + ".last_content_msg as last_content_msg",
			requiresJoin: threadLinkLastContentMessageLateral,
			sortable:     false,
			filterExpr:   "",
		},
		// joined_at is the caller's own join time (a rejoin yields a new thread_dialog row, so the newest
		// active one counts); null when the caller is not an active member.
		"joined_at": {
			sqlExpr:      resolveJoinedAtExpression(),
			aliasedExpr:  resolveJoinedAtExpression() + " as joined_at",
			requiresJoin: resolveJoinedAtJoin(),
			sortable:     true,
			filterExpr:   "",
			nullsLast:    true,
			keyType:      "timestamptz",
		},
		// counterpart_name sorts by the per-reader display name of the thread's counterpart.
		"counterpart_name": {
			sqlExpr:      resolveCounterpartNameExpression(),
			aliasedExpr:  "",
			requiresJoin: resolveCounterpartNameJoin(),
			sortable:     true,
			filterExpr:   "",
			nullsLast:    true,
			sortOnly:     true,
			keyType:      "text",
		},
		"last_msg_at": {
			sqlExpr:      "msg.id",
			aliasedExpr:  "msg.id as last_message_id",
			requiresJoin: threadLinkLastMessageLateral,
			sortable:     true,
			filterExpr:   "",
			keyType:      "uuid",
		},
		"variables": {
			sqlExpr:      "v.variables",
			aliasedExpr:  variablesBuild,
			requiresJoin: threadLinkVariables,
			sortable:     false,
			filterExpr:   "v.variables",
		},
		"bot_controller_id": {
			sqlExpr:      "t.bot_controller_id",
			aliasedExpr:  "t.bot_controller_id as bot_controller_id",
			requiresJoin: 0,
			sortable:     false,
			filterExpr:   "t.bot_controller_id",
		},
		"owner_bot_id": {
			sqlExpr:      "t.owner_bot_id",
			aliasedExpr:  "t.owner_bot_id as owner_bot_id",
			requiresJoin: 0,
			sortable:     false,
			filterExpr:   "t.owner_bot_id",
		},
		// The gate id comes from thread_dialog.via, so source is returned even before the gate
		// has a source_ref row; name/type are empty until then.
		"source": {
			sqlExpr:      threadSourceViaAlias + ".gate_id",
			aliasedExpr:  sourceSelectExpr,
			requiresJoin: threadLinkSource,
			sortable:     false,
			filterExpr:   "",
		},
		"source_name": {
			sqlExpr:      threadSourceRefAlias + ".name",
			aliasedExpr:  "",
			requiresJoin: threadLinkSource,
			sortable:     true,
			filterExpr:   "",
			nullsLast:    true,
			sortOnly:     true,
			keyType:      "text",
		},
		"queue": {
			sqlExpr:      threadQueueRefAlias + ".queue_id",
			aliasedExpr:  resolveQueueFieldExpression(),
			requiresJoin: resolveQueueJoin(),
			sortable:     false,
			filterExpr:   "",
		},
		"queue_name": {
			sqlExpr:      resolveQueueSortExpression(),
			aliasedExpr:  "",
			requiresJoin: resolveQueueJoin(),
			sortable:     true,
			filterExpr:   "",
			nullsLast:    true,
			sortOnly:     true,
			keyType:      "text",
		},
		"crm_contact_id": {
			sqlExpr:      "t.crm_contact_id",
			aliasedExpr:  "t.crm_contact_id as crm_contact_id",
			requiresJoin: 0,
			sortable:     false,
			filterExpr:   "t.crm_contact_id",
		},
	}
}

func (q *threadQueryObject) EnsureJoins(requiredJoin int) {
	if requiredJoin&threadLinkThreadDialog != 0 {
		q.linkThreadDialog()
	}

	if requiredJoin&threadLinkDirectSettings != 0 {
		q.linkDirectSettings()
	}

	if requiredJoin&threadLinkFullMembersLateral != 0 {
		q.linkFullMembersLateral()
	}

	if requiredJoin&threadLinkLastMessageLateral != 0 {
		q.linkLastMessageLateral()
	}

	if requiredJoin&threadLinkVariables != 0 {
		q.linkVariables()
	}

	if requiredJoin&threadLinkSource != 0 {
		q.linkSource()
	}

	if requiredJoin&threadLinkQueue != 0 {
		q.linkQueue()
	}

	if requiredJoin&threadLinkCounterpart != 0 {
		q.linkCounterpart()
	}

	if requiredJoin&threadLinkLastContentMessageLateral != 0 {
		q.linkLastContentMessageLateral()
	}
}

// WithCaller sets the searching contact. Call it before WithFields/WithKeyset so caller-relative
// fields (joined_at) and sort keys (counterpart_name) resolve against it.
func (q *threadQueryObject) WithCaller(callerID uuid.UUID) *threadQueryObject {
	q.callerID = callerID

	return q
}

// callerLiteral renders the caller id as a typed SQL literal; uuid.UUID cannot carry SQL.
func (q *threadQueryObject) callerLiteral() string {
	return uuidLiteral(q.callerID)
}

// uuidLiteral renders id as a typed SQL literal.
func uuidLiteral(id uuid.UUID) string {
	return fmt.Sprintf("'%s'::uuid", id.String())
}

func (q *threadQueryObject) callerJoinedAtSubquery() string {
	return fmt.Sprintf(`(
		select jd.created_at
		from %s jd
		where jd.thread_id = %s.id and jd.member_id = %s and jd.deleted_at is null
		order by jd.created_at desc
		limit 1
	)`, ThreadDialogTable, threadAlias, q.callerLiteral())
}

// counterpartDisplayExpr renders the name the caller (a uuid literal) sees for the contact aliased contactAlias.
// External callers (contact issuer other than webitel) see an operator's chat display name, falling
// back to the real name, and never the operator's username or phone; webitel callers and everyone
// else's counterparts are named by name, then username, then phone.
func counterpartDisplayExpr(contactAlias, callerLiteral string) string {
	return fmt.Sprintf(`case
		when %[1]s.issuer_id = '%[2]s'
			and coalesce(nullif((select ci.issuer_id from %[3]s ci where ci.id = %[4]s), ''), '%[2]s') <> '%[2]s'
		then coalesce(nullif(%[1]s.chat_display_name, ''), nullif(%[1]s.name, ''))
		else coalesce(nullif(%[1]s.name, ''), nullif(%[1]s.username, ''), nullif(%[1]s.phone, ''))
	end`, contactAlias, webitelIssuer, ContactTable, callerLiteral)
}

func (q *threadQueryObject) WithIDFilter(ids ...uuid.UUID) *threadQueryObject {
	if len(ids) != 0 {
		q.builder = q.builder.Where(squirrel.Eq{threadAlias + ".id": ids})
	}

	return q
}

func (q *threadQueryObject) WithSubject() *threadQueryObject {
	q.mustIncludeComputedSubject = true

	return q
}

func (q *threadQueryObject) WithDomainIDFilter(ids ...int) *threadQueryObject {
	if len(ids) != 0 {
		q.builder = q.builder.Where(squirrel.Eq{threadAlias + ".domain_id": ids})
	}

	return q
}

func (q *threadQueryObject) WithKindFilter(kinds ...model.ThreadKind) *threadQueryObject {
	if len(kinds) != 0 {
		q.builder = q.builder.Where(squirrel.Eq{threadAlias + ".kind": kinds})
	}

	return q
}

func (q *threadQueryObject) WithOwnerFilter(owners ...uuid.UUID) *threadQueryObject {
	if len(owners) != 0 {
		q.builder = q.builder.Where(squirrel.Eq{threadAlias + ".owner": owners})
	}

	return q
}

func (q *threadQueryObject) WithSearchFilter(term string) *threadQueryObject {
	if term == "" || !utf8.ValidString(term) {
		return q
	}

	q.mustIncludeComputedSubject = true
	q.EnsureJoins(threadLinkDirectSettings)

	pattern := LikeContains(term)

	q.builder = q.builder.Where(
		fmt.Sprintf(`(
			%[1]s.subject ilike ?
			or %[2]s.title ilike ?
			or exists (
				select 1
				from %[3]s member
				join %[4]s contact on contact.id = member.member_id
				where member.thread_id = %[1]s.id
				and member.deleted_at is null
				and (contact.name ilike ? or contact.username ilike ?)
			)
			or exists (
				select 1
				from %[5]s vars, jsonb_each(vars.variables) entry
				where vars.thread_id = %[1]s.id
				and coalesce(entry.value->>'value', entry.value #>> '{}', '') ilike ?
			)
		)`, threadAlias, threadDirectSettingsAlias, ThreadDialogTable, ContactTable, ThreadVariables),
		pattern, pattern, pattern, pattern, pattern,
	)

	return q
}

// WithCounterpartsSearchFilter matches term only against the display names of the other active
// participants (bots included; the caller never matches itself). Subject, title and variables are
// not searched. An empty term is a no-op.
func (q *threadQueryObject) WithCounterpartsSearchFilter(term string) *threadQueryObject {
	if term == "" || !utf8.ValidString(term) {
		return q
	}

	q.builder = q.builder.Where(
		fmt.Sprintf(`exists (
			select 1
			from %[2]s member
			join %[3]s cpc on cpc.id = member.member_id
			where member.thread_id = %[1]s.id
			and member.deleted_at is null
			and member.member_id <> %[4]s
			and (%[5]s) ilike ?
		)`, threadAlias, ThreadDialogTable, ContactTable, q.callerLiteral(), counterpartDisplayExpr("cpc", q.callerLiteral())),
		LikeContains(term),
	)

	return q
}

func (q *threadQueryObject) WithDescriptionFilter(description string) *threadQueryObject {
	if description != "" && utf8.ValidString(description) {
		q.builder = q.builder.Where(fmt.Sprintf("%s.description ~* ?", threadAlias), description)
	}

	return q
}

func (q *threadQueryObject) WithContactIDFilter(memberIDs ...uuid.UUID) *threadQueryObject {
	if len(memberIDs) != 0 {
		q.EnsureJoins(threadLinkThreadDialog)
		q.builder = q.builder.Where(squirrel.Eq{threadThreadDialogAlias + ".member_id": memberIDs})

		q.mustIncludeComputedSubject = true
		q.selfScoped = true
	}

	return q
}

// WithSharedMembersFilter narrows results to threads where selfID is an active member AND every contact in memberIDs is also an active member.
func (q *threadQueryObject) WithSharedMembersFilter(selfID uuid.UUID, memberIDs ...uuid.UUID) *threadQueryObject {
	if selfID == uuid.Nil {
		return q
	}

	q.EnsureJoins(threadLinkThreadDialog)
	q.builder = q.builder.Where(squirrel.Eq{threadThreadDialogAlias + ".member_id": selfID})
	q.builder = q.builder.Where(squirrel.Eq{threadThreadDialogAlias + ".deleted_at": nil})
	q.mustIncludeComputedSubject = true
	q.selfScoped = true

	if len(memberIDs) == 0 {
		return q
	}

	return q.withAllMembers(memberIDs)
}

// WithAllMembersFilter narrows results to threads where every contact in memberIDs is an active member,
// regardless of the caller's own membership. Ignored when memberIDs is empty.
func (q *threadQueryObject) WithAllMembersFilter(memberIDs ...uuid.UUID) *threadQueryObject {
	if len(memberIDs) == 0 {
		return q
	}

	return q.withAllMembers(memberIDs)
}

func (q *threadQueryObject) withAllMembers(memberIDs []uuid.UUID) *threadQueryObject {
	placeholders := make([]string, len(memberIDs))

	args := make([]any, 0, len(memberIDs)+1)
	for i, id := range memberIDs {
		placeholders[i] = "?"

		args = append(args, id)
	}

	args = append(args, len(memberIDs))

	q.builder = q.builder.Where(
		fmt.Sprintf(`%s.id IN (
			SELECT thread_id FROM %s
			WHERE member_id IN (%s)
			  AND deleted_at IS NULL
			GROUP BY thread_id
			HAVING COUNT(DISTINCT member_id) = ?
		)`, threadAlias, ThreadDialogTable, strings.Join(placeholders, ", ")),
		args...,
	)

	return q
}

// WithTagsFilter narrows results to threads the selfID contact has tagged with every one of the tags (AND semantics).
// If selfID is Nil or tags is empty, the filter is silently ignored.
func (q *threadQueryObject) WithTagsFilter(selfID uuid.UUID, tags ...string) *threadQueryObject {
	if selfID == uuid.Nil || len(tags) == 0 {
		return q
	}

	q.builder = q.builder.Where(
		fmt.Sprintf(`%s.id IN (
			SELECT thread_id FROM %s
			WHERE contact_id = ? AND tag = ANY(?)
			GROUP BY thread_id
			HAVING COUNT(DISTINCT tag) = ?
		)`, threadAlias, ThreadTagTable),
		selfID, tags, len(tags),
	)

	return q
}

// WithExcludeTagsFilter drops threads the selfID contact has tagged with any of the tags.
// If selfID is Nil or tags is empty, the filter is silently ignored.
func (q *threadQueryObject) WithExcludeTagsFilter(selfID uuid.UUID, tags ...string) *threadQueryObject {
	if selfID == uuid.Nil || len(tags) == 0 {
		return q
	}

	q.builder = q.builder.Where(
		fmt.Sprintf(`NOT EXISTS (
			SELECT 1 FROM %s
			WHERE thread_id = %s.id AND contact_id = ? AND tag = ANY(?)
		)`, ThreadTagTable, threadAlias),
		selfID, tags,
	)

	return q
}

// WithUnreadFilter narrows results to threads where the selfID contact has at least one unread message.
// If selfID is Nil or unread is false, the filter is silently ignored.
func (q *threadQueryObject) WithUnreadFilter(selfID uuid.UUID, unread bool) *threadQueryObject {
	if selfID == uuid.Nil || !unread {
		return q
	}

	q.EnsureJoins(threadLinkThreadDialog)
	q.builder = q.builder.Where(squirrel.Eq{threadThreadDialogAlias + ".member_id": selfID})
	q.builder = q.builder.Where(squirrel.Gt{threadThreadDialogAlias + ".unread_count": 0})

	return q
}

// WithQueuedFilter narrows results to threads the selfID contact received from a contact center queue.
// If selfID is Nil or queued is false, the filter is silently ignored.
func (q *threadQueryObject) WithQueuedFilter(selfID uuid.UUID, queued bool) *threadQueryObject {
	if selfID == uuid.Nil || !queued {
		return q
	}

	q.EnsureJoins(threadLinkThreadDialog)
	q.builder = q.builder.Where(squirrel.Eq{threadThreadDialogAlias + ".member_id": selfID})
	q.builder = q.builder.Where(squirrel.NotEq{threadThreadDialogAlias + ".queue_id": nil})

	return q
}

func (q *threadQueryObject) WithParticipantsFilter(selfID uuid.UUID, domainIDs []int, participants ...dto.ContactIdentity) *threadQueryObject {
	if selfID == uuid.Nil || len(participants) == 0 {
		return q
	}

	q.EnsureJoins(threadLinkThreadDialog)
	q.mustIncludeComputedSubject = true
	q.selfScoped = true

	q.builder = q.builder.Where(squirrel.Eq{threadThreadDialogAlias + ".member_id": selfID})
	q.builder = q.builder.Where(squirrel.Eq{threadThreadDialogAlias + ".deleted_at": nil})

	return q.withAllParticipants(domainIDs, participants)
}

// WithAllParticipantsFilter narrows results to threads where every (iss, sub) participant is an active
// member, regardless of the caller's own membership. Ignored when participants is empty.
func (q *threadQueryObject) WithAllParticipantsFilter(domainIDs []int, participants ...dto.ContactIdentity) *threadQueryObject {
	if len(participants) == 0 {
		return q
	}

	return q.withAllParticipants(domainIDs, participants)
}

func (q *threadQueryObject) withAllParticipants(domainIDs []int, participants []dto.ContactIdentity) *threadQueryObject {
	prefixArgs := make([]any, 0, len(domainIDs)+2*len(participants))

	domainPlaceholders := make([]string, len(domainIDs))
	for i, id := range domainIDs {
		domainPlaceholders[i] = "?"

		prefixArgs = append(prefixArgs, id)
	}

	pairPlaceholders := make([]string, len(participants))
	for i, p := range participants {
		pairPlaceholders[i] = "(?, ?)"

		prefixArgs = append(prefixArgs, p.Iss, p.Sub)
	}

	var domainClause string
	if len(domainIDs) != 0 {
		domainClause = fmt.Sprintf("c.domain_id IN (%s) AND ", strings.Join(domainPlaceholders, ", "))
	}

	cte := fmt.Sprintf(`WITH participant_contacts AS (
		SELECT c.id FROM %s c
		WHERE %s(c.issuer_id, c.subject_id) IN (%s)
	)`, ContactTable, domainClause, strings.Join(pairPlaceholders, ", "))

	q.builder = q.builder.Prefix(cte, prefixArgs...)

	q.builder = q.builder.Where(fmt.Sprintf(`%s.id IN (
		SELECT td2.thread_id FROM %s td2
		WHERE td2.member_id IN (SELECT id FROM participant_contacts)
		  AND td2.deleted_at IS NULL
		GROUP BY td2.thread_id
		HAVING COUNT(DISTINCT td2.member_id) = (SELECT COUNT(*) FROM participant_contacts)
	)`, threadAlias, ThreadDialogTable))

	return q
}

// WithAnyDialogScope binds the thread_dialog join to a single active dialog per thread, so a search
// that is not limited to the caller's own membership returns each thread once. The bot's dialog is
// preferred, making a direct thread's computed subject the customer's name.
func (q *threadQueryObject) WithAnyDialogScope() *threadQueryObject {
	q.EnsureJoins(threadLinkThreadDialog)
	q.builder = q.builder.Where(fmt.Sprintf(`%[1]s.id = (
		SELECT d.id FROM %[2]s d
		WHERE d.thread_id = %[3]s.id
		  AND d.deleted_at IS NULL
		ORDER BY d.is_bot DESC, d.created_at, d.id
		LIMIT 1
	)`, threadThreadDialogAlias, ThreadDialogTable, threadAlias))

	return q
}

func (q *threadQueryObject) WithoutDeletedAtFilter() *threadQueryObject {
	q.EnsureJoins(threadLinkThreadDialog)
	q.builder = q.builder.Where(squirrel.Eq{threadThreadDialogAlias + ".deleted_at": nil})

	return q
}

func (q *threadQueryObject) linkThreadDialog() {
	if q.join&threadLinkThreadDialog != 0 {
		return
	}

	q.join |= threadLinkThreadDialog

	q.builder = q.builder.InnerJoin(fmt.Sprintf(
		"%s %s on %s.thread_id = %s.id",
		ThreadDialogTable,
		threadThreadDialogAlias,
		threadThreadDialogAlias,
		threadAlias,
	))
}

func (q *threadQueryObject) linkDirectSettings() {
	if q.join&threadLinkDirectSettings != 0 {
		return
	}

	q.linkThreadDialog()

	q.join |= threadLinkDirectSettings

	q.builder = q.builder.LeftJoin(fmt.Sprintf(
		"%s %s on %s.thread_dialog_id = %s.id",
		DirectSettingsTable,
		threadDirectSettingsAlias,
		threadDirectSettingsAlias,
		threadThreadDialogAlias,
	))
}

func (q *threadQueryObject) linkFullMembersLateral() {
	if q.join&threadLinkFullMembersLateral != 0 {
		return
	}

	q.join |= threadLinkFullMembersLateral

	q.builder = q.builder.LeftJoin(fmt.Sprintf(`
		lateral (
			select jsonb_agg(
				jsonb_build_object(
					'id', %[1]s.id,
					'member_id', %[1]s.member_id,
					'created_at', %[1]s.created_at,
					'updated_at', %[1]s.updated_at,
					'role', %[1]s.thread_role,
					'via', %[1]s.via,
					'is_bot', %[1]s.is_bot,
					'auto_leave', %[1]s.auto_leave
				)
			) as members_data
			from %[4]s %[1]s
			where %[1]s.thread_id = %[5]s.id
			AND %[1]s.deleted_at IS NULL
		) %[6]s on true
	`, threadThreadDialogAlias, threadDirectSettingsAlias, DirectSettingsTable, ThreadDialogTable, threadAlias, threadMembersFullLateralAlias))
}

func (q *threadQueryObject) linkLastMessageLateral() {
	if q.join&threadLinkLastMessageLateral != 0 {
		return
	}

	q.join |= threadLinkLastMessageLateral

	q.builder = q.builder.LeftJoin(lastMessageLateral("last_msg", "msg", "", "m.id desc"))
}

// linkLastContentMessageLateral joins the newest non-system message of the thread (alias lcm).
func (q *threadQueryObject) linkLastContentMessageLateral() {
	if q.join&threadLinkLastContentMessageLateral != 0 {
		return
	}

	q.join |= threadLinkLastContentMessageLateral

	q.builder = q.builder.LeftJoin(lastMessageLateral(
		"last_content_msg", threadLastContentMsgAlias, fmt.Sprintf(" and m.type <> %d", systemMessageType), "m.id desc",
	))
}

// lastMessageLateral renders the lateral join of a thread's newest message as a JSON object named
// column under joinAlias; extraWhere narrows which messages qualify and orderBy ranks them.
func lastMessageLateral(column, joinAlias, extraWhere, orderBy string) string {
	return fmt.Sprintf(`
		lateral (
			select
				m.id,
				jsonb_build_object(
					'id', m.id,
					'sender_id', m.sender_id,
					'type', m.type,
					'body', m.body,
					'metadata', m.metadata,
					'created_at', m.created_at,
					'updated_at', m.updated_at,
					'documents', (
						select jsonb_agg(jsonb_build_object(
							'id', md.id, 'file_id', md.file_id, 'name', md.name,
							'mime', md.mime, 'size', md.size, 'created_at', md.created_at
						))
						from im_message.message_documents md
						where md.message_id = m.id
						and (m.type = 2 or (m.type=5 and m.interactive->'attachments'->'documents' is not null))
					),
					'images', (
						select jsonb_agg(jsonb_build_object(
							'id', mi.id, 'file_id', mi.file_id, 'mime', mi.mime,
							'thumbnails', mi.thumbnails, 'width', mi.width,
                        	'height', mi.height, 'created_at', mi.created_at
						))
						from im_message.message_images mi
						where mi.message_id = m.id and
						(m.type = 3 or (m.type=5 and m.interactive->'attachments'->'images' is not null))
					),
					'location', (
						select jsonb_build_object(
							'address', ml.address,
							'name', ml.name,
							'latitude', ml.latitude,
							'longitude', ml.longitude
						)
						from im_message.message_locations ml
						where m.type = 6 and m.id=ml.message_id
						limit 1
					),
					'contact', (
						select jsonb_build_object(
							'name', mc.name,
							'phone_number', mc.phone_number,
							'email', mc.email
						)
						from im_message.message_contacts mc
						where m.type = 7 and m.id=mc.message_id
						limit 1
					),
					'system', (
						select jsonb_build_object(
							'type', sm.type,
							'metadata', sm.metadata
							)
						from im_message.system_messages sm
						where m.type = 4 and sm.message_id=m.id
						limit 1
					),
					'interactive', m.interactive,
					'failures', (
						select jsonb_agg(jsonb_build_object(
							'member_id', e.member_id,
							'code', coalesce(e.error->>'code', ''),
							'message', coalesce(e.error->>'message', '')
						) order by e.failed_at)
						from im_message.message_errors e
						where e.message_id = m.id
					)
				) as %[1]s
			from im_message.messages m
			where m.thread_id = t.id
			  and m.deleted_at is null%[3]s
			order by %[4]s
			limit 1
		) as %[2]s on true
	`, column, joinAlias, extraWhere, orderBy)
}

// linkCounterpart joins the counterpart of the thread's active members (alias cp, column name).
func (q *threadQueryObject) linkCounterpart() {
	if q.join&threadLinkCounterpart != 0 {
		return
	}

	q.join |= threadLinkCounterpart

	q.builder = q.builder.LeftJoin(counterpartLateral(q.callerLiteral(), "d.deleted_at is null"))
}

// counterpartLateral renders the lateral join resolving one counterpart per thread (alias cp, column
// name): a member other than the caller that satisfies memberWhere (thread_dialog alias d). Bots rank
// last, then counterparts of another issuer than the caller (the customer for an operator, the
// operator for a customer), then the earliest joined.
func counterpartLateral(callerLiteral, memberWhere string) string {
	return fmt.Sprintf(`
		lateral (
			select %[1]s as name
			from %[2]s d
			join %[3]s c on c.id = d.member_id
			where d.thread_id = %[4]s.id
			  and %[7]s
			  and d.member_id <> %[5]s
			order by (%[1]s) is null, d.is_bot,
				(c.issuer_id = (select ci.issuer_id from %[3]s ci where ci.id = %[5]s)),
				d.created_at, d.id
			limit 1
		) %[6]s on true
	`, counterpartDisplayExpr("c", callerLiteral), ThreadDialogTable, ContactTable, threadAlias,
		callerLiteral, threadCounterpartAlias, memberWhere)
}

func (q *threadQueryObject) linkVariables() {
	if q.join&threadLinkVariables != 0 {
		return
	}

	q.join |= threadLinkVariables

	q.builder = q.builder.
		LeftJoin(`
			im_thread.conversation voc
			on voc.thread_id = t.id and voc.closed_at is null
		`).
		LeftJoin(`
			im_thread.thread_variables v
			on v.thread_id = t.id and v.conversation_id is null
		`).
		LeftJoin(`
			im_thread.thread_variables vc
			on vc.thread_id = t.id and vc.conversation_id = voc.id
		`)
}

func (q *threadQueryObject) linkSource() {
	if q.join&threadLinkSource != 0 {
		return
	}

	q.join |= threadLinkSource

	viaLateral, refJoin := sourceJoinClauses(threadAlias)
	q.builder = q.builder.LeftJoin(viaLateral).LeftJoin(refJoin)
}

// sourceJoinClauses returns the LEFT JOIN clauses that resolve a thread's
// provider gate (alias srcv) and its display row (alias src). threadTableAlias
// is the alias of im_thread.thread in the outer query.
func sourceJoinClauses(threadTableAlias string) (viaLateral, refJoin string) {
	// The first non-bot dialog row with a via carries the provider gate of the thread.
	viaLateral = fmt.Sprintf(`
		lateral (
			select sd.via as gate_id
			from %[1]s sd
			where sd.domain_id = %[2]s.domain_id and sd.thread_id = %[2]s.id
			  and sd.is_bot = false and sd.via is not null and sd.via <> ''
			order by (sd.deleted_at is not null), sd.created_at
			limit 1
		) %[3]s on true
	`, ThreadDialogTable, threadTableAlias, threadSourceViaAlias)

	refJoin = fmt.Sprintf(
		"%s %s on %s.gate_id = %s.gate_id and %s.deleted = false",
		SourceRefTable,
		threadSourceRefAlias,
		threadSourceRefAlias,
		threadSourceViaAlias,
		threadSourceRefAlias,
	)

	return viaLateral, refJoin
}

// queueScoped reports whether queue can be resolved for one caller.
func (q *threadQueryObject) queueScoped() bool {
	return q.selfScoped || q.queueOwnerID != uuid.Nil
}

// WithQueueOwner makes queue resolve from callerID's own thread_dialog row
// without narrowing the result: a caller that is not a member (e.g. a preview
// owner) still gets the thread, with a null queue. Used by Get with caller_id;
// self-scoped queries (Search) already resolve queue from td and need no owner.
func (q *threadQueryObject) WithQueueOwner(callerID uuid.UUID) *threadQueryObject {
	q.queueOwnerID = callerID

	return q
}

func (q *threadQueryObject) linkQueue() {
	if q.join&threadLinkQueue != 0 {
		return
	}

	q.join |= threadLinkQueue

	dialogAlias := threadThreadDialogAlias

	if q.selfScoped {
		q.linkThreadDialog()
	} else {
		// (domain_id, thread_id, member_id) is unique, so this joins at most one row.
		dialogAlias = threadQueueOwnerDialogAlias
		q.builder = q.builder.LeftJoin(fmt.Sprintf(
			"%s %s on %s.thread_id = %s.id and %s.domain_id = %s.domain_id and %s.member_id = ? and %s.deleted_at is null",
			ThreadDialogTable,
			dialogAlias,
			dialogAlias,
			threadAlias,
			dialogAlias,
			threadAlias,
			dialogAlias,
			dialogAlias,
		), q.queueOwnerID)
	}

	q.builder = q.builder.LeftJoin(fmt.Sprintf(
		"%s %s on %s.domain_id = %s.domain_id and %s.queue_id = %s.queue_id and %s.deleted = false",
		QueueRefTable,
		threadQueueRefAlias,
		threadQueueRefAlias,
		threadAlias,
		threadQueueRefAlias,
		dialogAlias,
		threadQueueRefAlias,
	))
}
