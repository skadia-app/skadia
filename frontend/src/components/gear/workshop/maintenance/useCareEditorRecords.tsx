import type { ReactNode } from 'react'
import { anchorDrifts, type AnchorDrift } from '../activityAnchors'
import { ReadState } from '../readState'
import { type TimeRecords, useTimeRecords } from '../useTimeRecords'
import type { CareEditor, CareRow } from './types'

/** What the editors of a maintenance plan need to know beyond the row they edit. */
export interface CareEditorRecords extends TimeRecords {
  /** The entries whose activity has been moved since. */
  drifts?: readonly AnchorDrift[]
}

function correctsEntry(editor: CareEditor) {
  return !!(
    (editor.kind === 'task' && editor.task) ||
    (editor.kind === 'event' && editor.event) ||
    (editor.kind === 'point' && editor.point)
  )
}

/**
 * Reads what a care editor needs for its equipment or part, wherever the editor was opened. A new entry can be
 * filled in while this loads; a correction waits, because it depends on what is recorded.
 */
export function useCareEditorRecords(
  editor: CareEditor,
  row?: CareRow,
): { records: CareEditorRecords; ready: boolean; state: ReactNode } {
  const target = row?.target
  const timed = editor.kind === 'task' || editor.kind === 'event' || editor.kind === 'point'
  const { records, loaded, operations } = useTimeRecords(target, row?.today?.gearId, timed)
  return {
    records: { ...records, drifts: loaded && anchorDrifts(loaded.anchorIssues ?? []) },
    ready: !correctsEntry(editor) || !!loaded,
    state: timed && !loaded && (
      <ReadState pending={operations.pending} failed={operations.failed} onRetry={operations.retry} />
    ),
  }
}
