import { keepPreviousData, useInfiniteQuery } from '@tanstack/react-query'
import { useMemo } from 'react'
import { api } from '../../api/client'
import type { ApiError } from '../../api/error'
import type { RunsResponse } from '../../api/types'
import { Button, Card, EmptyState, ErrorState, FilterBar, Loading, useListView } from '../../ui'
import { runsKey, runsPath, useRunFilterValues } from './queries'
import { defaultRunSort, runListFields, runsFilterOf } from './runFilters'
import { RunsTable } from './RunsTable'
import { useDebounced } from './useDebounced'
import './runs.css'

export interface RunsListProps {
  /** Only this job's runs (its source id); leave out for every job. */
  job?: number
  /** Shown when there is no run at all, with no filter set. */
  noRunsText: string
}

type Page = { before?: number; offset?: number } | undefined

/** The filter bar, the table and the button for the next page, shared by a job's History tab and the Runs page. */
export function RunsList({ job, noRunsText }: RunsListProps) {
  const values = useRunFilterValues()
  const fields = useMemo(() => runListFields(values.data, job === undefined), [values.data, job])
  const list = useListView({ fields, defaultSort: defaultRunSort })
  // The box and the address follow every key; the request waits for a pause in typing.
  const query = useDebounced(list.view.q.trim())
  const filter = runsFilterOf(list.view, query, job)
  // The newest-first order pages by run id; every other order pages by position.
  const newestFirst = list.view.sort.key === 'started' && list.view.sort.direction === 'desc'

  // One accumulating query per filter and order: a new one starts again at the first page, and a refetch
  // re-reads every loaded page in order from fresh cursors, so no run is lost or repeated between pages.
  const runs = useInfiniteQuery<RunsResponse, ApiError, { pages: RunsResponse[] }, unknown[], Page>({
    queryKey: [...runsKey, 'list', filter, 'pages'],
    initialPageParam: undefined,
    queryFn: ({ pageParam }) => api<RunsResponse>('GET', runsPath({ ...filter, ...pageParam, total: true })),
    getNextPageParam: (last): Page => {
      if (newestFirst) return last.next_before == null ? undefined : { before: last.next_before }
      return last.next_offset == null ? undefined : { offset: last.next_offset }
    },
    placeholderData: keepPreviousData,
  })

  // Offset paging can repeat a run when one arrives between two pages; show each run once.
  const loaded = useMemo(() => {
    const seen = new Set<number>()
    return (runs.data?.pages.flatMap((page) => page.runs) ?? []).filter((run) => !seen.has(run.id) && seen.add(run.id))
  }, [runs.data])
  const total = runs.data?.pages.at(-1)?.total ?? loaded.length
  // The bar goes only when nothing was asked for: not while a person is still clearing a search, whose empty
  // answer is still on screen (the typed text, the debounced query and placeholder data all say so).
  const noRuns = runs.data !== undefined && loaded.length === 0 && !list.filtered && query === '' && !runs.isPlaceholderData
  const empty = list.filtered ? 'No runs match these filters' : noRunsText

  return (
    <div className="runs-list">
      {!noRuns && (
        <FilterBar
          list={list}
          shown={total}
          total={total}
          noun={['run', 'runs']}
          searchLabel={job === undefined ? 'Job, label, environment, manifest or run id' : 'Label, environment, manifest or run id'}
        />
      )}
      {runs.isError && !runs.data ? (
        <ErrorState error={runs.error} onRetry={() => void runs.refetch()} />
      ) : !runs.data ? (
        <Loading />
      ) : (
        <Card flush>
          {loaded.length === 0 ? (
            <EmptyState title={empty} />
          ) : (
            <>
              <RunsTable runs={loaded} showJob={job === undefined} sorting={list.sorting} />
              {runs.isFetchNextPageError && (
                <div className="runs-more" role="alert">
                  <span>{`${newestFirst ? 'Older' : 'More'} runs could not be loaded. ${runs.error.message}`}</span>
                </div>
              )}
              {runs.hasNextPage && (
                <div className="runs-more">
                  <Button disabled={runs.isFetchingNextPage} onClick={() => void runs.fetchNextPage()}>
                    {newestFirst ? 'Load older' : 'Load more'}
                  </Button>
                </div>
              )}
            </>
          )}
        </Card>
      )}
    </div>
  )
}
