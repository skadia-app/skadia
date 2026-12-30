import { expect, it } from 'vitest'
import type { WorkshopOperation } from '@/api/workshop'
import { eventFacts, historyEvents, joinTransfers, type HistoryRelations } from './historyEvents'

const at = '2026-03-01T10:00:00Z'
function entry(part: string, order: number): WorkshopOperation {
  return {
    id: part,
    at,
    order,
    sequence: order,
    requestId: 'swap',
    version: 1,
    source: 'manual',
    kind: 'move',
    target: { kind: 'part', id: part },
    data: { moves: [{ partId: part, gearId: order === 1 ? undefined : 'bike' }] },
  }
}

it('shows a split replacement just once across loaded pages and a corrected installation', () => {
  const change = { gearId: 'bike', position: 'shift_lever_right', removedPartId: 'old', mountedPartId: 'new' }
  const ops = [entry('old', 1), { ...entry('new', 2), requestId: 'correction' }]
  const pages: HistoryRelations['exchanges'][] = [{ old: [change] }, { old: [change], new: [{ ...change }] }]
  for (const exchanges of pages) {
    const [event] = historyEvents(ops, { exchanges, batches: { new: 'swap' } })
    expect(event.operations).toHaveLength(2)
    expect(event.exchanges).toEqual([change])
    expect(eventFacts(event)).toEqual([])
  }
})

it('omits only the intermediate moves covered by a replacement, preserving their notes and other facts', () => {
  const change = {
    gearId: 'bike',
    position: 'shift_lever_right',
    removedPartId: 'old',
    mountedPartId: 'new',
    intermediateOperationIds: ['install', 'remove'],
  }
  const install = { ...entry('temporary', 2), id: 'install' }
  const remove = { ...entry('temporary', 3), id: 'remove', data: { moves: [{ partId: 'temporary' }] } }
  const other = entry('independent', 4)
  const ops = [entry('old', 1), install, remove, other, entry('new', 5)]
  const [event] = historyEvents(ops, { exchanges: { old: [change] } })
  expect(event.exchanges).toEqual([change])
  expect(eventFacts(event)).toEqual([other])
  expect(event.operations).toEqual(ops)

  const noted = { ...remove, data: { ...remove.data, reason: 'Fit checked' } }
  const [page] = historyEvents([install, noted, entry('new', 5)], { exchanges: { new: [change] } })
  expect(eventFacts(page)).toEqual([noted])
  expect(page.moved.has(noted.id)).toBe(true)

  const [partial] = historyEvents([install, remove], {})
  expect(eventFacts(partial)).toEqual([install, remove])
})

it('preserves both replacements when the two loaded carriers also change bikes', () => {
  const position = 'shift_lever_right'
  const first = { gearId: 'a', position, removedPartId: 'x', mountedPartId: 'y' }
  const second = { gearId: 'b', position, removedPartId: 'y', mountedPartId: 'x' }
  const [event] = historyEvents([entry('old', 1), entry('new', 2)], {
    exchanges: { old: [first, second], new: [{ ...first }, { ...second }] },
  })
  expect(joinTransfers(event.exchanges)).toEqual([first, second])
})

it('retains the selection of an exchanged remote even when explicitly empty', () => {
  for (const remoteFunctions of [[], ['fork', 'shock']]) {
    const move = { ...entry('remote', 2), data: { moves: [{ partId: 'remote', gearId: 'bike', remoteFunctions }] } }
    const [event] = historyEvents([move], { exchanges: { remote: [{ gearId: 'bike', mountedPartId: 'remote' }] } })
    expect(eventFacts(event)).toEqual([move])
  }
})
