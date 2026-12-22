package queryobject

import (
	"io"
	"strings"

	sq "github.com/Masterminds/squirrel"
	"github.com/google/uuid"
)

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func LikeContains(term string) string {
	return "%" + likeEscaper.Replace(term) + "%"
}

func CompactSQL(s string) string {
	var (
		r = strings.NewReader(s)
		w strings.Builder
	)

	w.Grow(int(r.Size()))

	var (
		err  error
		char rune
		last rune
		hold rune

		isSpace = func() (is bool) {
			switch char {
			case '\t', '\n', '\v', '\f', '\r', ' ', 0x85, 0xA0:
				is = true
			}

			return is // false
		}
		isPunct = func(char rune) (is bool) {
			switch char {
			// none; start of text
			case 0:
				is = true
			// special
			// ':' USES [squirrel] for :named parameters, and
			// '@' USES [pgx.NamedArgs] for @named parameters,
			//     so we need to keep the SPACE before them if there were any
			//     (e.g. "select @ThreadID" must not collapse to "select@ThreadID").
			case ',', '(', ')', '[', ']', ';', '\'', '"': // , ':', '@':
				is = true
			// operators
			case '+', '-', '*', '/', '<', '>', '=', '~', '!', '#', '%', '^', '&', '|':
				is = true
			}

			return is // false
		}
		isQuote = func() (is bool) {
			switch char {
			case '\'', '"': // SQUOTE, DQUOTE:
				is = true
			}

			return is // false
		}
		// context
		space   bool // [IN] [w]hite[sp]ace(s)
		quote   rune // [IN] [l]i[t]eral(s); *QUOTE(s)
		comment rune // [IN] [c]o[m]ment; [-|*]
		// helpers
		isComment = func() bool {
			switch comment {
			case '-':
				{
					// comment: close(\n)
					if char == '\n' { // EOL
						space = true // inject
						comment = 0  // close
						hold = 0     // clear
					}

					return true // still IN ...
				}
			case '*':
				{
					// comment: close(*/)
					if hold == 0 && char == '*' {
						// MAY: close(*/)
						hold = char
						// need more data ...
					} else if hold == '*' && char == '/' {
						space = true // inject
						comment = 0  // close
						hold = 0     // clear
					}

					return true // still IN ...
				}
				// default: 0
			}
			// NOTE: (comment == 0)
			switch hold {
			// comment: start(--)
			case '-': // single-line
				{
					if char == hold {
						hold = 0       // clear
						comment = char // start

						return true
					}

					return false
				}
			// comment: start(/*)
			case '/': // multi-line
				{
					if char == '*' {
						hold = 0       // clear
						comment = char // start

						return true
					}

					return false
				}
			case 0:
				{
					// NOTE: (hold == 0)
					switch char {
					case '-':
					case '/':
					default:
						// NOT alike ...
						return false
					}
					// need more data ...
					hold = char
					// DO NOT write(!)
					return true
				}
			default:
				{
					// NO match
					// need to write hold[ed] char
					return false
				}
			}
		}
		isLiteral = func() bool {
			if !isQuote() || last == '\\' { // ESC(\')
				return quote > 0 // We are IN ?
			}
			// close(?)
			if quote == char { // inLiteral(?)
				quote = 0

				return true // as last
			}
			// start(!)
			quote = char

			return true
		}
		// [re]write
		output = func() {
			if hold > 0 {
				if _, err := w.WriteRune(hold); err != nil {
					return
				}

				last = hold
				hold = 0
			}

			if space {
				space = false

				if !isPunct(last) && !isPunct(char) {
					if _, err := w.WriteRune(' '); err != nil { // INJECT SPACE(' ')
						return
					}
				}
			}

			if _, err := w.WriteRune(char); err != nil {
				return
			}

			last = char
		}
	)

	var e int

	for {
		char, _, err = r.ReadRune()
		if err != nil {
			break
		}

		e++ // char index position

		if isComment() {
			// suppress; DO NOT write(!)
			continue
		}

		if isLiteral() {
			// [re]write: as is (!)
			output()

			continue
		}

		if isSpace() {
			// fold sequence ...
			space = true

			continue
		}
		// [re]write: [hold]char
		output()
	}

	if err != io.EOF {
		panic(err)
	}

	return w.String()
}

// mergedThreadIDsFilter matches rows of the given threads and of every thread
// absorbed into them by a contact merge, followed recursively through
// im_thread.thread_merge (absorbed -> survivor chains). UNION stops on a
// cycle, which the merge never creates anyway.
func mergedThreadIDsFilter(column string, threadIDs []uuid.UUID) sq.Sqlizer {
	return sq.Expr(CompactSQL(column+` = any(array(
		with recursive merged(id) as (
			select unnest(?::uuid[])
			union
			select m.absorbed_thread_id
			from `+ThreadMergeTable+` m
			join merged on m.survivor_thread_id = merged.id
		)
		select id from merged
	))`), threadIDs)
}

// memberThreadsFilter matches rows of the threads the contact is an active
// member of and of every thread absorbed into them. The array is uncorrelated,
// so Postgres computes it once per query.
func memberThreadsFilter(column string, contactID uuid.UUID) sq.Sqlizer {
	return sq.Expr(CompactSQL(column+` = any(array(
		with recursive merged(id) as (
			select member.thread_id
			from `+ThreadDialogTable+` member
			where member.member_id = ?::uuid and member.deleted_at is null
			union
			select m.absorbed_thread_id
			from `+ThreadMergeTable+` m
			join merged on m.survivor_thread_id = merged.id
		)
		select id from merged
	))`), contactID)
}

// maxMergeDepth stops the walk on a cycle, which the merge never creates anyway.
const maxMergeDepth = 100

// survivorColumn is the last thread in the merge chain of the message's thread
// where the caller is an active member, so that the caller can open it; null
// when there is none. Without a caller it is the end of the chain.
func survivorColumn(callerID uuid.UUID) sq.Sqlizer {
	args := []any{maxMergeDepth}
	membership := ""

	if callerID != uuid.Nil {
		membership = `where exists (
			select 1 from ` + ThreadDialogTable + ` member
			where member.thread_id = chain.id and member.member_id = ?::uuid and member.deleted_at is null
		)`

		args = append(args, callerID)
	}

	return sq.Expr(CompactSQL(`(
		with recursive chain(id, depth) as (
			select m.survivor_thread_id, 1
			from `+ThreadMergeTable+` m
			where m.absorbed_thread_id = v_messages.thread_id
			union all
			select m.survivor_thread_id, chain.depth + 1
			from `+ThreadMergeTable+` m
			join chain on m.absorbed_thread_id = chain.id
			where chain.depth < ?
		)
		select chain.id
		from chain
		`+membership+`
		order by chain.depth desc
		limit 1
	) as survivor_thread_id`), args...)
}
