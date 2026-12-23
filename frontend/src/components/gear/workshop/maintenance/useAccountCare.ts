import { anchorDrifts } from '../activityAnchors'
import { useRecords } from '../useRecords'
import type { CareRecords } from './careDependents'

/**
 * Reads the complete maintenance log, all readings and all operations of the account, so that nothing that depends
 * on a removed task or series is missed because a page shows only one tab, period or place.
 */
export function useAccountCare(enabled: boolean) {
  const events = useRecords({ view: 'history', section: 'events' }, enabled, true)
  const points = useRecords({ view: 'history', section: 'points' }, enabled, true)
  const operations = useRecords({ view: 'history', section: 'operations' }, enabled, true)
  const reads = [events, points, operations]
  const pending = reads.some(read => read.pending)
  const failed = reads.some(read => read.failed)
  const records: CareRecords | undefined =
    enabled && !pending && !failed && operations.view
      ? {
          events: events.view?.events ?? [],
          points: points.view?.points ?? [],
          operations: operations.view.operations,
          drifts: anchorDrifts(operations.view.anchorIssues ?? []),
        }
      : undefined
  return {
    records,
    pending,
    failed,
    retry: () => {
      for (const read of reads) if (read.failed) void read.retry()
    },
  }
}
