import { useMemo } from 'react'
import { useAssistant } from '../assistant/context'
import { useInventory } from '../inventory/queries'
import { useJobs } from '../jobs/queries'
import { useMe } from '../../auth/session'
import { buildItems } from './items'
import type { PaletteItem } from './types'

/** The palette's entries for the person signed in, from the data the app already loads. */
export function usePaletteItems(): PaletteItem[] {
  const me = useMe()
  const jobsQuery = useJobs()
  const inventory = useInventory()
  const assistant = useAssistant()

  return useMemo(
    () =>
      buildItems({
        me,
        jobs: jobsQuery.data?.jobs ?? [],
        environments: inventory.data?.environments ?? [],
        services: inventory.data?.services ?? [],
        assistantVisible: assistant.visible,
        assistantStatus: assistant.status,
      }),
    [me, jobsQuery.data, inventory.data, assistant.visible, assistant.status],
  )
}
