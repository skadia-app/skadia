import type { ComponentType, WorkshopTemplate } from '@/lib/generatedGearSchema'
import type { WorkshopMount, WorkshopRow } from '@/api/workshop'
import { gearSchemaLabelCandidates } from '@/lib/gearSchemaHelpers'
import { comparePartGroups, mountedPartGroup, type PartGroup } from './partGroups'
import type { WorkshopPartMaintenance, WorkshopPartTaskState } from './partPresentation'

export type PartMaintenanceFilter = 'all' | 'due' | 'warning' | 'measurement' | 'unknown' | 'none'

function matchesMaintenance(value: WorkshopPartMaintenance | undefined, filter: PartMaintenanceFilter): boolean {
  if (filter === 'all') return true
  if (!value) return false
  if (filter === 'none') return value.hasRecurring === false || (!value.tasks.length && value.hasRecurring !== true)
  return value.tasks.some(
    task => task.state === filter || (filter === 'due' && (task.state === 'overdue' || task.state === 'measurement')),
  )
}

export function partSearchTypes(types: ReadonlyMap<string, ComponentType>, search: string) {
  const term = search.trim().toLocaleLowerCase()
  if (term.length < 2) return new Set<string>()
  const matches = new Set<string>()
  for (const [key, type] of types) {
    const names = [
      ...gearSchemaLabelCandidates(type),
      ...(type.workshop?.synonyms ?? []).flatMap(item => Object.values(item)),
    ]
    if (names.some(name => name.toLocaleLowerCase().includes(term))) matches.add(key)
  }
  for (const [key, type] of types) {
    const seen = new Set([key])
    for (let parent = type.parentKey; parent && !seen.has(parent); parent = types.get(parent)?.parentKey) {
      if (matches.has(parent)) {
        matches.add(key)
        break
      }
      seen.add(parent)
    }
  }
  return matches
}

export function includePartRows(
  rows: readonly WorkshopRow[],
  maintenance?: ReadonlyMap<string, WorkshopPartMaintenance>,
  filter: PartMaintenanceFilter = 'all',
) {
  return rows.filter(row => row.target.kind === 'part' && matchesMaintenance(maintenance?.get(row.target.id), filter))
}

export interface PartTreeNode {
  row: WorkshopRow
  children: PartTreeNode[]
}

export interface PartTreeGroup extends PartGroup {
  nodes: PartTreeNode[]
}

export function groupPartRows(
  rows: WorkshopRow[],
  types: ReadonlyMap<string, ComponentType>,
  template: WorkshopTemplate | undefined,
  mount: WorkshopMount | undefined,
) {
  const nodes = new Map(rows.map(row => [row.target.id, { row, children: [] } as PartTreeNode]))
  const parents = new Map<string, string>()
  for (const row of rows) {
    const location = mount === 'asOf' ? row.at : row.today
    // Historical effective spans alone cannot establish their physical parent.
    if (row.group && (row.group.gearId !== location.gearId || row.group.start !== location.since)) continue
    if (location.parentId && nodes.has(location.parentId)) parents.set(row.target.id, location.parentId)
  }
  const groupMap = new Map<string, PartTreeGroup>()
  for (const node of nodes.values()) {
    const id = node.row.target.id
    let parent = parents.get(id)
    const visited = new Set([id])
    for (let ancestor = parent; ancestor; ancestor = parents.get(ancestor)) {
      if (visited.has(ancestor)) {
        parent = undefined
        break
      }
      visited.add(ancestor)
    }
    if (parent) {
      nodes.get(parent)?.children.push(node)
      continue
    }
    const row = node.row
    const location = mount === 'asOf' ? row.at : row.today
    const mounted = mountedPartGroup(types, row.typeKey, template, row.group?.position ?? location.slot)
    const group = groupMap.get(mounted.key)
    if (group) group.nodes.push(node)
    else groupMap.set(mounted.key, { ...mounted, nodes: [node] })
  }
  return [...groupMap.values()].sort(comparePartGroups)
}

export function partTreeNodes(nodes: PartTreeNode[]): PartTreeNode[] {
  return nodes.flatMap(node => [node, ...partTreeNodes(node.children)])
}

const urgency: Partial<Record<WorkshopPartTaskState, number>> = { overdue: 4, due: 3, measurement: 3, warning: 2 }

/** How pressing a part's open work is; 0 without any. The ratio only orders tasks of the same state. */
function partUrgency(value?: WorkshopPartMaintenance) {
  return Math.max(
    0,
    ...(value?.tasks ?? []).map(task => {
      const level = urgency[task.state]
      return level ? level + Math.min(task.ratio ?? 0, 9) / 10 : 0
    }),
  )
}

/** The part whose open work is most pressing; without any, the first part of the list. */
export function mostUrgentPart(
  rows: readonly WorkshopRow[],
  maintenance: ReadonlyMap<string, WorkshopPartMaintenance> | undefined,
) {
  let best = rows[0]?.target.id
  let highest = 0
  for (const row of rows) {
    const score = partUrgency(maintenance?.get(row.target.id))
    if (score > highest) {
      highest = score
      best = row.target.id
    }
  }
  return best
}

/** Groups and parts with open work first, each assembly placed by its most pressing part; the rest keeps its order. */
export function urgentFirst<T extends { nodes: PartTreeNode[] }>(
  groups: readonly T[],
  maintenance: ReadonlyMap<string, WorkshopPartMaintenance> | undefined,
): T[] {
  // Each node is scored once, with what is mounted on it, before anything is sorted.
  const order = (nodes: readonly PartTreeNode[]): { score: number; nodes: PartTreeNode[] } => {
    const scored = nodes.map(node => {
      const children = order(node.children)
      const score = Math.max(partUrgency(maintenance?.get(node.row.target.id)), children.score)
      return { score, node: { ...node, children: children.nodes } }
    })
    scored.sort((a, b) => b.score - a.score)
    return { score: scored[0]?.score ?? 0, nodes: scored.map(item => item.node) }
  }
  return groups
    .map(group => ({ group, ...order(group.nodes) }))
    .sort((a, b) => b.score - a.score)
    .map(({ group, nodes }) => ({ ...group, nodes }))
}
