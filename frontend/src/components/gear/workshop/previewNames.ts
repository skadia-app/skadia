import type { WorkshopPreview, WorkshopTarget } from '@/api/workshop'
import { nameOf } from './rows'

type TargetLabel = (target: WorkshopTarget) => string | undefined

/** Names what a preview mentions: with the rows of the page, else with the names the server sends along. */
export function previewLabel(preview: Pick<WorkshopPreview, 'names'>, known?: TargetLabel): TargetLabel {
  return target => {
    const sent = preview.names?.[target.id]
    return known?.(target) ?? (sent && nameOf(sent))
  }
}
