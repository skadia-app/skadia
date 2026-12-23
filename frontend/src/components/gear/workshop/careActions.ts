import type { WorkshopRow } from '@/api/workshop'
import type { CareEditor } from './maintenance/types'
import type { WorkshopPartChange, WorkshopPartTask } from './partPresentation'

/** Opens the editor for the work, reading, interval or series behind a task of a part or of equipment. */
export function careActions(row: WorkshopRow, onChange?: WorkshopPartChange, onCare?: (editor: CareEditor) => void) {
  const { target, care } = row
  return {
    record(task: WorkshopPartTask) {
      if (task.kind === 'measurement') onCare?.({ kind: 'point', target, seriesId: task.id })
      else onChange?.('service', row, task.id)
    },
    edit(task: WorkshopPartTask) {
      if (task.kind === 'measurement') {
        const series = care?.series?.find(item => item.id === task.id)
        if (series) onCare?.({ kind: 'series', target, series })
        return
      }
      const definition = care?.definitions?.find(item => item.id === task.id)
      if (definition) onCare?.({ kind: 'task', target, task: definition })
    },
  }
}
