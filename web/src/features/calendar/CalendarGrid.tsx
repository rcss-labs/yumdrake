import type { CalendarView, CalendarWeek } from './calendarModel'

export interface CalendarGridProps {
  view: CalendarView
  weeks: CalendarWeek[]
  /** Where a month cell's "+N more" link goes: the week view of that day. */
  weekHref: (dayKey: string) => string
}

/** The month or week table. Task W2 builds it. */
export function CalendarGrid({ view, weeks }: CalendarGridProps) {
  return <table aria-label="Calendar" data-view={view} data-weeks={weeks.length} />
}
