package queryobject

import "fmt"

func MergedVariablesExpr(threadVars, conversationVars string) string {
	return fmt.Sprintf(`(
		coalesce((
			select jsonb_object_agg(e.key, e.value || '{"scope":"thread"}'::jsonb)
			from jsonb_each(%[1]s.variables) e
		), '{}'::jsonb)
		|| coalesce((
			select jsonb_object_agg(e.key, e.value || '{"scope":"conversation"}'::jsonb)
			from jsonb_each(%[2]s.variables) e
		), '{}'::jsonb)
	)`, threadVars, conversationVars)
}
