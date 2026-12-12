package store

import (
	"context"
	"fmt"
	"time"
)

// AssistantUsageByPerson returns the people who asked in p, most cost first,
// then by name. UnitsToday counts from today whatever the period.
func AssistantUsageByPerson(ctx context.Context, db DBTX, p AssistantPeriod, today time.Time) ([]AssistantPersonUsage, error) {
	rows, err := db.Query(ctx, `
SELECT s.user_id,
       CASE WHEN s.user_id = 0 THEN 'Weekly digests'
            ELSE coalesce(nullif(u.name, ''), u.email, 'Deleted user #' || s.user_id) END AS name,
       coalesce(u.email, ''),
       coalesce((SELECT array_agg(DISTINCT g.name ORDER BY g.name)
                   FROM group_members gm JOIN groups g ON g.id = gm.group_id
                  WHERE gm.user_id = s.user_id), '{}') AS group_names,
       s.answers, s.cost_micros, s.limit_hits, s.last_at,
       coalesce((SELECT sum(r.units_in + r.units_out) FROM assistant_requests r
                  WHERE r.user_id = s.user_id AND r.started_at >= $3), 0) AS units_today
  FROM (SELECT user_id,
               count(*) AS answers,
               sum(cost_micros) AS cost_micros,
               count(*) FILTER (WHERE outcome = 'budget') AS limit_hits,
               max(started_at) AS last_at
          FROM assistant_requests
         WHERE started_at >= $1 AND started_at < $2
         GROUP BY user_id) s
  LEFT JOIN users u ON u.id = s.user_id
 ORDER BY s.cost_micros DESC, name, s.user_id`, p.From, p.To, today)
	if err != nil {
		return nil, fmt.Errorf("assistant usage by person: %w", mapError(err))
	}
	defer rows.Close()
	out := []AssistantPersonUsage{}
	for rows.Next() {
		var r AssistantPersonUsage
		if err := rows.Scan(&r.UserID, &r.Name, &r.Email, &r.Groups, &r.Answers, &r.CostMicros, &r.LimitHits, &r.LastAt, &r.UnitsToday); err != nil {
			return nil, fmt.Errorf("assistant usage by person: scan: %w", mapError(err))
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("assistant usage by person: %w", mapError(err))
	}
	return out, nil
}

// AssistantUsageByGroup returns every group with a member, most cost first,
// then by name.
func AssistantUsageByGroup(ctx context.Context, db DBTX, p AssistantPeriod) ([]AssistantGroupUsage, error) {
	rows, err := db.Query(ctx, `
WITH members AS (
    SELECT DISTINCT gm.group_id, gm.user_id
      FROM group_members gm JOIN users u ON u.id = gm.user_id
     WHERE NOT u.disabled
), reqs AS (
    SELECT user_id, task, count(*) AS answers, sum(cost_micros) AS cost_micros,
           count(*) FILTER (WHERE outcome = 'budget') AS limit_hits
      FROM assistant_requests
     WHERE started_at >= $1 AND started_at < $2
     GROUP BY user_id, task
), per_task AS (
    SELECT m.group_id, r.task,
           sum(r.answers) AS answers, sum(r.cost_micros) AS cost_micros, sum(r.limit_hits) AS limit_hits
      FROM members m JOIN reqs r ON r.user_id = m.user_id
     GROUP BY m.group_id, r.task
), totals AS (
    SELECT group_id, sum(answers)::bigint AS answers, sum(cost_micros)::bigint AS cost_micros,
           sum(limit_hits)::bigint AS limit_hits
      FROM per_task
     GROUP BY group_id
), top_task AS (
    SELECT DISTINCT ON (group_id) group_id, task
      FROM per_task
     ORDER BY group_id, answers DESC, task
), people AS (
    SELECT m.group_id, count(*) AS members, count(a.user_id) AS active
      FROM members m
      LEFT JOIN (SELECT DISTINCT user_id FROM reqs) a ON a.user_id = m.user_id
     GROUP BY m.group_id
)
SELECT g.id, g.name, p.members, p.active,
       coalesce(t.answers, 0), coalesce(t.cost_micros, 0), coalesce(t.limit_hits, 0),
       coalesce(tt.task, '')
  FROM groups g
  JOIN people p ON p.group_id = g.id
  LEFT JOIN totals t ON t.group_id = g.id
  LEFT JOIN top_task tt ON tt.group_id = g.id
 ORDER BY 6 DESC, g.name, g.id`, p.From, p.To)
	if err != nil {
		return nil, fmt.Errorf("assistant usage by group: %w", mapError(err))
	}
	defer rows.Close()
	out := []AssistantGroupUsage{}
	for rows.Next() {
		var r AssistantGroupUsage
		if err := rows.Scan(&r.GroupID, &r.Name, &r.Members, &r.Active, &r.Answers, &r.CostMicros, &r.LimitHits, &r.TopTask); err != nil {
			return nil, fmt.Errorf("assistant usage by group: scan: %w", mapError(err))
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("assistant usage by group: %w", mapError(err))
	}
	return out, nil
}

// AssistantGroupMemberIDs returns the ids of a group's members who are not
// disabled, ascending; ErrNotFound when the group does not exist.
func AssistantGroupMemberIDs(ctx context.Context, db DBTX, groupID int64) ([]int64, error) {
	var exists bool
	if err := db.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM groups WHERE id = $1)", groupID).Scan(&exists); err != nil {
		return nil, fmt.Errorf("assistant group members: %w", mapError(err))
	}
	if !exists {
		return nil, fmt.Errorf("assistant group members: group %d: %w", groupID, ErrNotFound)
	}
	rows, err := db.Query(ctx, `
SELECT DISTINCT u.id FROM group_members gm JOIN users u ON u.id = gm.user_id
 WHERE gm.group_id = $1 AND NOT u.disabled ORDER BY u.id`, groupID)
	if err != nil {
		return nil, fmt.Errorf("assistant group members: %w", mapError(err))
	}
	defer rows.Close()
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("assistant group members: scan: %w", mapError(err))
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("assistant group members: %w", mapError(err))
	}
	return ids, nil
}

// AssistantGrantedPeople counts the people who are not disabled and may use
// the assistant: members of a group with a use_assistant grant or of an admin
// group.
func AssistantGrantedPeople(ctx context.Context, db DBTX) (int64, error) {
	var n int64
	err := db.QueryRow(ctx, `
SELECT count(DISTINCT u.id)
  FROM users u
  JOIN group_members gm ON gm.user_id = u.id
  JOIN groups g ON g.id = gm.group_id
 WHERE NOT u.disabled
   AND (g.admin OR EXISTS (SELECT 1 FROM grants gr WHERE gr.group_id = g.id AND gr.action = 'use_assistant'))`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("assistant granted people: %w", mapError(err))
	}
	return n, nil
}
