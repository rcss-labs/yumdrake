package api

// Temporary: keeps the contract's names in use until the handlers use them.
// The manager deletes this file when the workstreams are merged.
var _ = []any{
	errUsageCalcTODO, resolveUsagePeriod, projectedMonthUSD, readCategory, usageAlerts,
	usageAlertInput{}, dayCount{}, personCount{},
	periodThisMonth, periodLastMonth, period7Days, period30Days,
	alertLimitReached, alertErrorBurst, alertOverPace,
	assistantUsageView{}, assistantSubjectUsageView{}, assistantActivityView{},
	assistantUsagePeriod{}, assistantUsageTotalsView{}, assistantUsageDay{}, assistantTaskRow{},
	assistantCardRow{}, assistantReadsView{}, assistantPersonRow{}, assistantGroupRow{},
	assistantAlert{}, assistantActivityItem{},
}
