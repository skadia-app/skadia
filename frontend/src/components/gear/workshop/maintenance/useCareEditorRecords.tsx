import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopOperation, WorkshopView } from '@/api/workshop'
import { activitiesWithDrift, anchorDrifts, type AnchorDrift } from '../activityAnchors'
import { mutedClass } from '../controls'
import { historyEditability } from '../history/historyModel'
import { ReadState } from '../readState'
import { type TimeRecords, useTimeRecords } from '../useTimeRecords'
import type { CareRecords } from './careDependents'
import type { CareEditor, CareRow } from './types'
import { useAccountCare } from './useAccountCare'

/** What the editors of a maintenance plan need to know beyond the row they edit. */
export interface CareEditorRecords extends TimeRecords {
  /** The entries whose activity has been moved since. */
  drifts?: readonly AnchorDrift[]
  operation?: WorkshopOperation
  measurementSeries?: WorkshopView['measurementSeries']
  /** The records of the account, for a deletion that other entries can depend on. */
  care?: CareRecords
}

function editedEntry(editor: CareEditor) {
  if ('task' in editor) return editor.task
  if ('event' in editor) return editor.event
  if ('point' in editor) return editor.point
  if ('series' in editor) return editor.series
}

/**
 * Reads what a care editor needs for its equipment or part, wherever the editor was opened. A new entry can be
 * filled in while this loads; a correction and a deletion wait, because they depend on what is recorded.
 */
export function useCareEditorRecords(
  editor: CareEditor,
  row?: CareRow,
): { records: CareEditorRecords; ready: boolean; state: ReactNode } {
  const { t } = useTranslation()
  const target = row?.target
  const entry = editedEntry(editor)
  const removes = editor.kind === 'deleteTask' || editor.kind === 'deleteSeries'
  const care = useAccountCare(removes)
  const timed = !!entry || editor.kind === 'task' || editor.kind === 'event' || editor.kind === 'point'
  const { records, loaded, operations } = useTimeRecords(target, row?.today?.gearId, timed && !removes)
  const entries = removes ? care.records?.operations : records.operations
  const operation = entry?.operationId ? entries?.find(item => item.id === entry.operationId) : undefined
  if (operation && historyEditability(operation) === 'recorded') {
    return {
      records: {},
      ready: false,
      state: (
        <p role="alert" className={mutedClass}>
          {t('workshop.history.correction.readOnly')}
        </p>
      ),
    }
  }
  if (removes)
    return {
      records: { care: care.records, operation },
      ready: !!care.records,
      state: !care.records && <ReadState pending={care.pending} failed={care.failed} onRetry={care.retry} />,
    }
  const drifts = loaded && anchorDrifts(loaded.anchorIssues)
  const drift = drifts?.find(item => item.operationId === operation?.id)
  const activities = activitiesWithDrift(
    records.activities,
    drift,
    (drift && loaded?.activityTitles?.[drift.activityId]) || t('workshop.history.activity.untitled'),
  )
  return {
    records: { ...records, activities, operation, drifts, measurementSeries: loaded?.measurementSeries },
    ready: !entry || !!loaded,
    state: timed && !loaded && (
      <ReadState pending={operations.pending} failed={operations.failed} onRetry={operations.retry} />
    ),
  }
}
