package store

import (
	"context"
	"fmt"
)

// AssistantAccessGroup is a group whose members may use the assistant, with the number of its members who are
// not disabled.
type AssistantAccessGroup struct {
	GroupID int64
	Name    string
	Members int64
}

// AssistantAccessGroups lists the groups with a use_assistant grant, and the administrator groups (whose
// members may always use it), by name.
func AssistantAccessGroups(ctx context.Context, db DBTX) ([]AssistantAccessGroup, error) {
	rows, err := db.Query(ctx, `
SELECT g.id, g.name,
       (SELECT count(DISTINCT gm.user_id) FROM group_members gm JOIN users u ON u.id = gm.user_id
         WHERE gm.group_id = g.id AND NOT u.disabled)
  FROM groups g
 WHERE g.admin OR EXISTS (SELECT 1 FROM grants gr WHERE gr.group_id = g.id AND gr.action = 'use_assistant')
 ORDER BY g.name, g.id`)
	if err != nil {
		return nil, fmt.Errorf("assistant access groups: %w", mapError(err))
	}
	defer rows.Close()
	groups := []AssistantAccessGroup{}
	for rows.Next() {
		var group AssistantAccessGroup
		if err := rows.Scan(&group.GroupID, &group.Name, &group.Members); err != nil {
			return nil, fmt.Errorf("assistant access groups: scan: %w", err)
		}
		groups = append(groups, group)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("assistant access groups: %w", mapError(err))
	}
	return groups, nil
}
