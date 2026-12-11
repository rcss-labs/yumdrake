package store

import "context"

// AssistantUsageTotalsFor sums the requests that started in p.
func AssistantUsageTotalsFor(ctx context.Context, db DBTX, p AssistantPeriod) (AssistantUsageTotals, error) {
	return AssistantUsageTotals{}, errAssistantUsageTODO
}

// AssistantDailyUsage returns every local day of p, oldest first; userIDs nil
// means everyone, otherwise only those people's requests count.
func AssistantDailyUsage(ctx context.Context, db DBTX, p AssistantPeriod, userIDs []int64) ([]AssistantDayUsage, error) {
	return nil, errAssistantUsageTODO
}

// AssistantUsageByTask returns the tasks used in p, most cost first; userIDs
// as in AssistantDailyUsage.
func AssistantUsageByTask(ctx context.Context, db DBTX, p AssistantPeriod, userIDs []int64) ([]AssistantTaskUsage, error) {
	return nil, errAssistantUsageTODO
}

// AssistantCardUsageFor returns run, rerun_failed and cancel, in that order,
// always all three.
func AssistantCardUsageFor(ctx context.Context, db DBTX, p AssistantPeriod) ([]AssistantCardUsage, error) {
	return nil, errAssistantUsageTODO
}

// AssistantReadsByRoute counts the assistant.read audit entries in p by route,
// most first.
func AssistantReadsByRoute(ctx context.Context, db DBTX, p AssistantPeriod) ([]AssistantReadCount, error) {
	return nil, errAssistantUsageTODO
}
