import { expect, it } from 'vitest'
import type { WorkshopPartMaintenance, WorkshopPartTaskState } from './partPresentation'
import type { WorkshopRow } from '@/api/workshop'
import { mostUrgentPart, urgentFirst, type PartTreeNode } from './partTree'

const node = (id: string, children: PartTreeNode[] = []): PartTreeNode => ({
  row: { target: { kind: 'part', id }, name: id } as WorkshopRow,
  children,
})
const task = (state: WorkshopPartTaskState, ratio?: number): WorkshopPartMaintenance => ({
  tasks: [{ id: state, label: state, state, ratio }],
})
const maintenance = new Map([
  ['chain', task('upcoming', 0.4)],
  ['fork', task('warning', 0.9)],
  ['tire', task('overdue', 1.2)],
])
const groups = [
  { key: 'drive', nodes: [node('chain')] },
  { key: 'suspension', nodes: [node('shock'), node('fork')] },
  { key: 'wheels', nodes: [node('rear'), node('front', [node('tube'), node('tire')])] },
]

it('puts groups, assemblies and parts with open work first and keeps the order of the rest', () => {
  const ordered = urgentFirst(groups, maintenance)
  expect(ordered.map(group => group.key)).toEqual(['wheels', 'suspension', 'drive'])
  expect(ordered[0].nodes.map(item => item.row.name)).toEqual(['front', 'rear'])
  expect(ordered[0].nodes[0].children.map(item => item.row.name)).toEqual(['tire', 'tube'])
  expect(ordered[1].nodes.map(item => item.row.name)).toEqual(['fork', 'shock'])
  expect(urgentFirst(groups, undefined)).toEqual(groups)
})

it('opens the part with the most pressing work, or the first one', () => {
  const rows = ['chain', 'fork', 'tire'].map(id => node(id).row)
  expect(mostUrgentPart(rows, maintenance)).toBe('tire')
  expect(mostUrgentPart(rows, undefined)).toBe('chain')
})
