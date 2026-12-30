package queryobject

import (
	"fmt"
	"slices"
	"unicode/utf8"

	"github.com/Masterminds/squirrel"
	"github.com/google/uuid"

	"github.com/webitel/im-thread-service/internal/domain/model"
)

const (
	searchLeftLinkMembersLateral = 1 << iota
	searchLeftLinkLastMessageLateral
	searchLeftLinkSource
	searchLeftLinkQueue
	searchLeftLinkDirectSettings
	searchLeftLinkCounterpart
)

const (
	searchLeftDialogOverlap  = "%[1]s.created_at <= lm.left_at and (%[1]s.deleted_at is null or %[1]s.deleted_at >= lm.joined_at)"
	searchLeftMessageOverlap = " and m.created_at between lm.joined_at and lm.left_at"
)

var searchLeftSubjectExpr = fmt.Sprintf(
	"coalesce(case when %[1]s.kind = %[2]d then %[3]s.title else %[1]s.subject end, '')",
	threadAlias, model.ThreadDirect, threadDirectSettingsAlias,
)

type searchLeftQueryObject struct {
	*baseQueryObject[*searchLeftQueryObject]

	memberID uuid.UUID
}

func NewSearchLeftQueryObject(memberID uuid.UUID) *searchLeftQueryObject {
	from := fmt.Sprintf("%s %s", ThreadTable, threadAlias)

	obj := &searchLeftQueryObject{memberID: memberID}
	obj.baseQueryObject = newBaseQueryObject(from, obj)

	obj.builder = obj.builder.Prefix(fmt.Sprintf(`
		WITH membership_periods AS (
			SELECT
				id,
				thread_id,
				member_id,
				created_at AS joined_at,
				deleted_at AS left_at,
				queue_id
			FROM %s
			WHERE member_id = ?
			  AND deleted_at IS NOT NULL
		)
	`, ThreadDialogTable), memberID)

	obj.builder = obj.builder.
		InnerJoin("membership_periods lm ON lm.thread_id = t.id").
		// "id" above is the membership-period row, not the thread id;
		// always select the real thread id too for callers that need it
		// (e.g. tag enrichment). Column() appends, unlike ToSQL()'s Columns().
		Column("t.id AS thread_ref_id")

	return obj
}

func (q *searchLeftQueryObject) DefaultFields() []string {
	return []string{
		"id", "domain_id", "created_at", "updated_at",
		"kind", "owner", "subject", "description", "members", "last_msg",
		"crm_contact_id", "source", "queue",
	}
}

func (q *searchLeftQueryObject) FieldsMetadata() map[string]fieldMetadata {
	return map[string]fieldMetadata{
		"id": {
			sqlExpr:     "lm.id",
			aliasedExpr: "lm.id as id",
			sortable:    true,
		},
		"domain_id": {
			sqlExpr:     "t.domain_id",
			aliasedExpr: "t.domain_id as domain_id",
			sortable:    true,
		},
		"created_at": {
			sqlExpr:     "lm.joined_at",
			aliasedExpr: "lm.joined_at as created_at",
			sortable:    true,
		},
		"updated_at": {
			sqlExpr:     "lm.left_at",
			aliasedExpr: "lm.left_at as updated_at",
			sortable:    true,
		},
		"kind": {
			sqlExpr:     "t.kind",
			aliasedExpr: "t.kind as kind",
			sortable:    true,
		},
		"owner": {
			sqlExpr:     "t.owner",
			aliasedExpr: "t.owner as owner",
			sortable:    true,
		},
		"subject": {
			sqlExpr:      searchLeftSubjectExpr,
			aliasedExpr:  searchLeftSubjectExpr + " as subject",
			requiresJoin: searchLeftLinkDirectSettings,
			sortable:     true,
		},
		"counterpart_name": {
			sqlExpr:      threadCounterpartAlias + ".name",
			requiresJoin: searchLeftLinkCounterpart,
			sortable:     true,
			nullsLast:    true,
			sortOnly:     true,
		},
		"duration": {
			sqlExpr:  "(lm.left_at - lm.joined_at)",
			sortable: true,
			sortOnly: true,
		},
		"description": {
			sqlExpr:     "t.description",
			aliasedExpr: "t.description as description",
			sortable:    true,
		},
		"crm_contact_id": {
			sqlExpr:     "t.crm_contact_id",
			aliasedExpr: "t.crm_contact_id as crm_contact_id",
			sortable:    false,
		},
		"members": {
			sqlExpr:      "m.members_data",
			aliasedExpr:  "coalesce(m.members_data, '[]'::jsonb) as members",
			requiresJoin: searchLeftLinkMembersLateral,
			sortable:     false,
		},
		"last_msg": {
			sqlExpr:      "msg.last_msg",
			aliasedExpr:  "msg.last_msg as last_msg",
			requiresJoin: searchLeftLinkLastMessageLateral,
			sortable:     false,
		},
		"source": {
			sqlExpr:      threadSourceViaAlias + ".gate_id",
			aliasedExpr:  sourceSelectExpr,
			requiresJoin: searchLeftLinkSource,
			sortable:     false,
		},
		"source_name": {
			sqlExpr:      threadSourceRefAlias + ".name",
			aliasedExpr:  "",
			requiresJoin: searchLeftLinkSource,
			sortable:     true,
			nullsLast:    true,
			sortOnly:     true,
		},
		"queue": {
			sqlExpr: threadQueueRefAlias + ".queue_id",
			aliasedExpr: fmt.Sprintf(`
				case when %[1]s.queue_id is null then null
				else jsonb_build_object('id', %[1]s.queue_id, 'name', %[1]s.name) end as queue
			`, threadQueueRefAlias),
			requiresJoin: searchLeftLinkQueue,
			sortable:     false,
		},
		"queue_name": {
			sqlExpr:      threadQueueRefAlias + ".name",
			aliasedExpr:  "",
			requiresJoin: searchLeftLinkQueue,
			sortable:     true,
			nullsLast:    true,
			sortOnly:     true,
		},
	}
}

func (q *searchLeftQueryObject) EnsureJoins(requiredJoin int) {
	if requiredJoin&searchLeftLinkDirectSettings != 0 {
		q.linkDirectSettings()
	}

	if requiredJoin&searchLeftLinkMembersLateral != 0 {
		q.linkMembersLateral()
	}

	if requiredJoin&searchLeftLinkLastMessageLateral != 0 {
		q.linkLastMessageLateral()
	}

	if requiredJoin&searchLeftLinkSource != 0 {
		q.linkSource()
	}

	if requiredJoin&searchLeftLinkQueue != 0 {
		q.linkQueue()
	}

	if requiredJoin&searchLeftLinkCounterpart != 0 {
		q.linkCounterpart()
	}
}

func (q *searchLeftQueryObject) ToSQL() (string, []any, error) {
	if len(q.sortFields) == 0 {
		q.builder = q.builder.OrderBy("lm.left_at DESC")
	}

	if !slices.ContainsFunc(q.sortFields, isIDSort) {
		q.sortFields = append(q.sortFields, "+id")
	}

	return q.baseQueryObject.ToSQL()
}

func isIDSort(sort string) bool {
	return len(sort) > 1 && sort[1:] == "id"
}

func (q *searchLeftQueryObject) WithDomainIDFilter(id int) *searchLeftQueryObject {
	if id != 0 {
		q.builder = q.builder.Where(squirrel.Eq{"t.domain_id": id})
	}

	return q
}

func (q *searchLeftQueryObject) WithKindFilter(kinds ...model.ThreadKind) *searchLeftQueryObject {
	if len(kinds) != 0 {
		q.builder = q.builder.Where(squirrel.Eq{"t.kind": kinds})
	}

	return q
}

// WithSearchFilter narrows results to threads whose name, as the member saw it, contains term
// case-insensitively. Empty or invalid UTF-8 term is a no-op.
func (q *searchLeftQueryObject) WithSearchFilter(term string) *searchLeftQueryObject {
	if term == "" || !utf8.ValidString(term) {
		return q
	}

	q.EnsureJoins(searchLeftLinkDirectSettings)
	q.builder = q.builder.Where(searchLeftSubjectExpr+" ilike ?", LikeContains(term))

	return q
}

// WithCounterpartsSearchFilter matches term only against the display names of the other participants
// whose membership overlapped the period. Empty or invalid UTF-8 term is a no-op.
func (q *searchLeftQueryObject) WithCounterpartsSearchFilter(term string) *searchLeftQueryObject {
	if term == "" || !utf8.ValidString(term) {
		return q
	}

	caller := uuidLiteral(q.memberID)

	q.builder = q.builder.Where(
		fmt.Sprintf(`exists (
			select 1
			from %[2]s member
			join %[3]s cpc on cpc.id = member.member_id
			where member.thread_id = %[1]s.id
			and %[6]s
			and member.member_id <> %[4]s
			and (%[5]s) ilike ?
		)`, threadAlias, ThreadDialogTable, ContactTable, caller, counterpartDisplayExpr("cpc", caller),
			fmt.Sprintf(searchLeftDialogOverlap, "member")),
		LikeContains(term),
	)

	return q
}

// WithIDsFilter narrows results to the given threads, matched by the real thread id
// rather than the membership-period id the rows carry as "id". Empty ids is a no-op.
func (q *searchLeftQueryObject) WithIDsFilter(ids ...uuid.UUID) *searchLeftQueryObject {
	if len(ids) != 0 {
		q.builder = q.builder.Where(squirrel.Eq{threadAlias + ".id": ids})
	}

	return q
}

// WithTagsFilter narrows results to threads the memberID has tagged with every one of the tags (AND semantics).
// If memberID is Nil or tags is empty, the filter is silently ignored.
func (q *searchLeftQueryObject) WithTagsFilter(memberID uuid.UUID, tags ...string) *searchLeftQueryObject {
	if memberID == uuid.Nil || len(tags) == 0 {
		return q
	}

	q.builder = q.builder.Where(
		fmt.Sprintf(`%s.id IN (
			SELECT thread_id FROM %s
			WHERE contact_id = ? AND tag = ANY(?)
			GROUP BY thread_id
			HAVING COUNT(DISTINCT tag) = ?
		)`, threadAlias, ThreadTagTable),
		memberID, tags, len(tags),
	)

	return q
}

func (q *searchLeftQueryObject) linkDirectSettings() {
	if q.join&searchLeftLinkDirectSettings != 0 {
		return
	}

	q.join |= searchLeftLinkDirectSettings
	q.builder = q.builder.LeftJoin(fmt.Sprintf(
		"%s %s on %s.thread_dialog_id = lm.id",
		DirectSettingsTable,
		threadDirectSettingsAlias,
		threadDirectSettingsAlias,
	))
}

func (q *searchLeftQueryObject) linkMembersLateral() {
	if q.join&searchLeftLinkMembersLateral != 0 {
		return
	}

	q.join |= searchLeftLinkMembersLateral
	q.builder = q.builder.LeftJoin(fmt.Sprintf(`
		lateral (
			select jsonb_agg(
				jsonb_build_object(
					'id', %[1]s.id,
					'member_id', %[1]s.member_id,
					'created_at', %[1]s.created_at,
					'updated_at', %[1]s.updated_at,
					'role', %[1]s.thread_role
				)
			) as members_data
			from (
				select distinct on (td_src.member_id)
				       td_src.id, td_src.member_id, td_src.created_at, td_src.updated_at, td_src.thread_role
				from %[2]s td_src
				where td_src.thread_id = %[3]s.id
				  and %[4]s
				order by td_src.member_id, td_src.deleted_at desc nulls last
			) %[1]s
		) m on true
	`, threadThreadDialogAlias, ThreadDialogTable, threadAlias, fmt.Sprintf(searchLeftDialogOverlap, "td_src")))
}

func (q *searchLeftQueryObject) linkLastMessageLateral() {
	if q.join&searchLeftLinkLastMessageLateral != 0 {
		return
	}

	q.join |= searchLeftLinkLastMessageLateral
	q.builder = q.builder.LeftJoin(lastMessageLateral(
		"last_msg", "msg", searchLeftMessageOverlap,
		fmt.Sprintf("(m.type = %d), m.created_at desc", systemMessageType),
	))
}

func (q *searchLeftQueryObject) linkCounterpart() {
	if q.join&searchLeftLinkCounterpart != 0 {
		return
	}

	q.join |= searchLeftLinkCounterpart
	q.builder = q.builder.LeftJoin(counterpartLateral(
		uuidLiteral(q.memberID), fmt.Sprintf(searchLeftDialogOverlap, "d"),
	))
}

func (q *searchLeftQueryObject) linkSource() {
	if q.join&searchLeftLinkSource != 0 {
		return
	}

	q.join |= searchLeftLinkSource
	viaLateral, refJoin := sourceJoinClauses(threadAlias)
	q.builder = q.builder.LeftJoin(viaLateral).LeftJoin(refJoin)
}

func (q *searchLeftQueryObject) linkQueue() {
	if q.join&searchLeftLinkQueue != 0 {
		return
	}

	q.join |= searchLeftLinkQueue
	// The queue is the one the member received this membership period through (lm.queue_id).
	// The (domain_id, queue_id) PK join keeps at most one row.
	q.builder = q.builder.LeftJoin(fmt.Sprintf(
		"%s %s on %s.domain_id = %s.domain_id and %s.queue_id = lm.queue_id and %s.deleted = false",
		QueueRefTable,
		threadQueueRefAlias,
		threadQueueRefAlias,
		threadAlias,
		threadQueueRefAlias,
		threadQueueRefAlias,
	))
}
