package store

import (
	"context"
	"time"
)

// AssistantUsageByPerson returns the people who asked in p, most cost first.
func AssistantUsageByPerson(ctx context.Context, db DBTX, p AssistantPeriod, today time.Time) ([]AssistantPersonUsage, error) {
	return nil, errAssistantUsageTODO
}

// AssistantUsageByGroup returns every group with a member, most cost first.
func AssistantUsageByGroup(ctx context.Context, db DBTX, p AssistantPeriod) ([]AssistantGroupUsage, error) {
	return nil, errAssistantUsageTODO
}

// AssistantGroupMemberIDs returns the ids of a group's members who are not
// disabled, ascending; ErrNotFound when the group does not exist.
func AssistantGroupMemberIDs(ctx context.Context, db DBTX, groupID int64) ([]int64, error) {
	return nil, errAssistantUsageTODO
}

// AssistantGrantedPeople counts the people who are not disabled and may use
// the assistant: members of a group with a use_assistant grant or of an admin
// group.
func AssistantGrantedPeople(ctx context.Context, db DBTX) (int64, error) {
	return 0, errAssistantUsageTODO
}
