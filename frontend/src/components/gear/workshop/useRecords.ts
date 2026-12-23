import { useEffect, useMemo } from 'react'
import { useWorkshopPages, type WorkshopQuery, type WorkshopView } from '@/api/workshop'
import { WORKSHOP_PAGE_LIMIT } from '@/api/workshopGuard'

type Pages = Pick<ReturnType<typeof useWorkshopPages>, 'hasNextPage' | 'fetchNextPage' | 'isFetching' | 'isError'>

/** Reads every page of a list one after another while the complete list is wanted; stops at an error. */
export function useAllPages({ hasNextPage, fetchNextPage, isFetching, isError }: Pages, wanted: boolean) {
  useEffect(() => {
    if (wanted && hasNextPage && !isFetching && !isError) void fetchNextPage()
  }, [wanted, hasNextPage, fetchNextPage, isFetching, isError])
}

// Only fetch subsequent pages automatically where the complete set is
// required, e.g. for an editor that must see every occupied position.
export function useRecords(query: WorkshopQuery, enabled = true, complete = false) {
  const result = useWorkshopPages({ limit: WORKSHOP_PAGE_LIMIT, ...query }, enabled)
  const { data, hasNextPage, fetchNextPage, isFetching, isError } = result
  useAllPages(result, enabled && complete)
  const view = useMemo(() => {
    const pages = data?.pages
    if (!pages?.length) return
    const head = pages[0]
    if (pages.some(page => page.revision !== head.revision)) return
    if (pages.length === 1) return head
    const combined: WorkshopView = {
      ...head,
      nextCursor: pages.at(-1)?.nextCursor,
      // Each page describes only its own entries.
      activityTitles: Object.assign({}, ...pages.map(p => p.activityTitles)),
      exchanges: Object.assign({}, ...pages.map(p => p.exchanges)),
      batches: Object.assign({}, ...pages.map(p => p.batches)),
      priorIdentities: Object.assign({}, ...pages.map(p => p.priorIdentities)),
      cancelled: Object.assign({}, ...pages.map(p => p.cancelled)),
      measurementSeries: Object.assign({}, ...pages.map(p => p.measurementSeries)),
      receipts: pages.flatMap(p => p.receipts ?? []),
    }
    switch (head.section) {
      case 'items':
        combined.items = pages.flatMap(p => p.items)
        break
      case 'evidence':
        combined.evidence = pages.flatMap(p => p.evidence)
        break
      case 'intervals':
        combined.intervals = pages.flatMap(p => p.intervals)
        break
      case 'audit':
        combined.audit = pages.flatMap(p => p.audit ?? [])
        break
      case 'operations':
        combined.operations = pages.flatMap(p => p.operations)
        break
      case 'legacyConflicts':
        combined.legacyConflicts = pages.flatMap(p => p.legacyConflicts ?? [])
        break
      case 'proposals':
        combined.proposals = pages.flatMap(p => p.proposals ?? [])
        break
      case 'conflicts':
        combined.conflicts = pages.flatMap(p => p.conflicts ?? [])
        break
      case 'notices':
        if (head.notices) combined.notices = { ...head.notices, rows: pages.flatMap(p => p.notices?.rows ?? []) }
        break
      case 'events':
        combined.events = pages.flatMap(p => p.events ?? [])
        break
      case 'points':
        combined.points = pages.flatMap(p => p.points ?? [])
        break
    }
    return combined
  }, [data])
  return {
    view,
    more: hasNextPage,
    load: () => {
      if (!isFetching) void fetchNextPage()
    },
    pending: enabled && (result.isPending || (complete && hasNextPage)),
    failed: enabled && (isError || (!!data && !view)),
    retry: result.refetch,
  }
}
