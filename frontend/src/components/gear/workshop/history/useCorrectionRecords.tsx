import { useCallback, useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopQuery, WorkshopRow } from '@/api/workshop'
import { evidenceActivities } from '../activityLabel'
import { ReadState } from '../readState'
import type { CareRecords } from '../maintenance/careDependents'
import { useAccountCare } from '../maintenance/useAccountCare'
import { useRecords } from '../useRecords'
import type { RemovableCare } from './types'

type Scope = Pick<WorkshopQuery, 'view' | 'gear' | 'part' | 'mount'>
type Selection = Pick<WorkshopQuery, 'from' | 'through' | 'asOf' | 'activity' | 'position'>

/**
 * What the correction of a history entry needs to know: the order of all
 * entries of the scope, the activities it can be anchored to and, for a
 * cancellation, the postings, services and readings that depend on it.
 */
export function useCorrectionRecords(scope: Scope, activitiesOf: Selection | undefined, editing: boolean) {
  const { t } = useTranslation()
  const [needed, setNeeded] = useState({ bookings: false, care: false, taskNames: false })
  const anchors = useRecords({ ...scope, ...activitiesOf, section: 'evidence' }, editing && !!activitiesOf, true)
  const context = useRecords({ ...scope, section: 'operations' }, editing, true)
  const findingCosts = editing && needed.bookings
  const findingCare = editing && needed.care
  const findingTasks = editing && (needed.care || needed.taskNames)
  const costs = useRecords({ view: 'costs', section: 'items', limit: 1 }, findingCosts)
  const service = useRecords({ view: 'history', section: 'events' }, findingCosts, true)
  const care = useAccountCare(findingCare)
  // Tasks and series are referred to by an id that outlives their corrections; the inventory names it.
  const inventory = useRecords({ view: 'inventory', mount: 'all' }, findingTasks, true)
  const onNeedCancellationContext = useCallback(
    (bookings: boolean, care: boolean, taskNames: boolean) => setNeeded({ bookings, care, taskNames }),
    [],
  )
  const reads = [context, costs, service, care, inventory]
  const pending = reads.some(records => records.pending)
  const failed = reads.some(records => records.failed)
  return {
    anchors: anchors.view,
    context: context.view,
    /** Belongs to the dialog of the open correction. */
    dialog: {
      orderOperations: context.view?.operations,
      operationBatches: context.view?.batches,
      activities: evidenceActivities(anchors.view?.evidence, t),
      costs: findingCosts && !service.pending && !service.failed ? costs.view?.costs : undefined,
      serviceEvents: service.view?.events,
      taskNames: Object.fromEntries(
        inventory.view?.items?.flatMap(row => (row.care?.definitions ?? []).map(task => [task.id, task.name])) ?? [],
      ),
      careRecords: findingCare ? removable(care.records, inventory.view?.items) : undefined,
      onNeedCancellationContext,
      editorReady: !pending && !failed,
      editorReadState: editing && (
        <div className="space-y-2">
          <ReadState
            pending={pending}
            failed={failed}
            onRetry={() => {
              for (const records of reads) if (records.failed) void records.retry()
            }}
          />
          {(anchors.pending || anchors.failed) && (
            <ReadState pending={anchors.pending} failed={anchors.failed} onRetry={anchors.retry} />
          )}
        </div>
      ),
    },
  }
}

function removable(records?: CareRecords, rows?: readonly WorkshopRow[]): RemovableCare | undefined {
  if (!records || !rows) return undefined
  return {
    ...records,
    tasks: rows.flatMap(row => row.care?.definitions ?? []),
    series: rows.flatMap(row => row.care?.series ?? []),
  }
}
