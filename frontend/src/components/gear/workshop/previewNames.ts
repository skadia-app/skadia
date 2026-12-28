import type { WorkshopPreview, WorkshopTarget } from '@/api/workshop'
import { nameOf, targetKey } from './rows'

type TargetLabel = (target: WorkshopTarget) => string | undefined

/** Names what a preview mentions, including parts and assemblies it creates. */
export function previewLabel(
  preview: Pick<WorkshopPreview, 'names'> & Partial<Pick<WorkshopPreview, 'operations'>>,
  known?: TargetLabel,
): TargetLabel {
  const created = new Map<string, string>()
  for (const op of preview.operations ?? []) {
    const name = op.data?.identity?.name
    if (op.kind === 'create' && name && op.target?.id) created.set(targetKey(op.target), name)
  }
  return target => {
    const sent = preview.names?.[target.id]
    return known?.(target) ?? (sent && nameOf(sent)) ?? created.get(targetKey(target))
  }
}
