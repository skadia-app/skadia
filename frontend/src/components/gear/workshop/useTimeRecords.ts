import { useTranslation } from 'react-i18next'
import type { WorkshopOperation, WorkshopTarget } from '@/api/workshop'
import { evidenceActivities } from './activityLabel'
import type { ChangeTimeActivity } from './changeTimeValue'
import { useRecords } from './useRecords'

/** What an entry can be placed at in time: before or after an activity, or among the entries of the same moment. */
export interface TimeRecords {
  /** Every entry of the equipment or part; missing until all are loaded. */
  operations?: readonly WorkshopOperation[]
  /** The activities an entry can be placed before or after. */
  activities?: readonly ChangeTimeActivity[]
}

/** Reads the entries and activities of equipment or a part while an editor for them is open. */
export function useTimeRecords(target: WorkshopTarget | undefined, gearId: string | undefined, enabled: boolean) {
  const { t } = useTranslation()
  const operations = useRecords(
    {
      view: 'history',
      ...(target?.kind === 'gear' ? { gear: target.id } : { part: target?.id }),
      mount: 'period',
      section: 'operations',
    },
    enabled && !!target,
    true,
  )
  // A mounted part is maintained around the activities of its equipment.
  const equipment = target?.kind === 'gear' ? target.id : gearId
  const evidence = useRecords(
    equipment
      ? { view: 'equipment', gear: equipment, section: 'evidence' }
      : { view: 'part', part: target?.id, section: 'evidence' },
    enabled && !!target,
    true,
  )
  const loaded = operations.pending || operations.failed ? undefined : operations.view
  const records: TimeRecords = {
    operations: loaded?.operations,
    activities: evidenceActivities(evidence.view?.evidence, t),
  }
  return { records, loaded, operations }
}
