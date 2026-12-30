import type {
  WorkshopEvidence,
  WorkshopExchange,
  WorkshopOperation,
  WorkshopRow,
  WorkshopTarget,
  WorkshopView,
} from '@/api/workshop'
import { holderOf, lookup, nameOf, targetKey } from '../rows'
import { useRecords } from '../useRecords'
import { operationForEdit } from '../operationEdit'
import { operationTargets } from './historyModel'
import type { HistorySection } from './types'

export function useHistoryLabels({
  rows,
  section,
  operations,
  audit,
  intervals,
  exchanges,
  cancelled,
}: {
  rows: readonly WorkshopRow[]
  section: HistorySection
  operations: readonly WorkshopOperation[]
  audit: readonly WorkshopOperation[]
  intervals: WorkshopView['intervals'] | undefined
  exchanges: NonNullable<WorkshopView['exchanges']>
  cancelled: NonNullable<WorkshopView['cancelled']>
}) {
  const listed = section === 'operations' || section === 'audit'
  const shownTargets = [
    ...(listed ? Object.values(exchanges).flat() : []).flatMap(exchangeTargets),
    ...(section === 'operations'
      ? operations.map(operationForEdit)
      : section === 'audit'
        ? [...audit, ...Object.values(cancelled)]
        : []
    ).flatMap(inventoryTargets),
    ...(section === 'intervals' ? (intervals ?? []) : []).flatMap(item => [
      { kind: 'part' as const, id: item.partId },
      { kind: 'gear' as const, id: item.gearId },
      ...(item.recorded ? [holderOf(item.recorded)].filter(target => target !== undefined) : []),
    ]),
  ]
  // Stored or retired targets may no longer be present in the selected rows.
  const unnamed = shownTargets.some(target => target.kind !== 'account' && target.id && !lookup(rows, target))
  const inventory = useRecords({ view: 'inventory', mount: 'all' }, unnamed, true)
  const known = inventory.view?.items ?? []
  const targetLabel = (target: WorkshopTarget) => {
    const row = lookup(rows, target) ?? lookup(known, target)
    return row && nameOf(row)
  }
  return { known, targetLabel }
}

function inventoryTargets(operation: WorkshopOperation) {
  const targets = operationTargets(operation)
  if (!operation.origin || !operation.evidenceOnly) return targets
  return targets.filter(target => targetKey(target) !== targetKey(operation.target))
}

function exchangeTargets({ gearId, parentId, removedPartId, mountedPartId }: WorkshopExchange): WorkshopTarget[] {
  const parts = [parentId, removedPartId, mountedPartId].filter(id => id !== undefined)
  return [...parts.map(id => ({ kind: 'part', id })), ...(gearId ? [{ kind: 'gear', id: gearId }] : [])]
}

/** Activity titles the loaded views name: anchors and reviews of operations, and evidence rows. */
export function titlesOf(
  views: readonly (WorkshopView | undefined)[],
  evidence: readonly (readonly WorkshopEvidence[] | undefined)[],
) {
  const titles = new Map<string, string>()
  for (const view of views) for (const [id, title] of Object.entries(view?.activityTitles ?? {})) titles.set(id, title)
  for (const rows of evidence)
    for (const row of rows ?? []) if (row.activityTitle) titles.set(row.activityId, row.activityTitle)
  return titles
}
