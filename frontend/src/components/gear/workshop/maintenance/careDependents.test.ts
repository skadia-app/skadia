import { describe, expect, it } from 'vitest'
import type { ServiceEvent } from '@/api/workshop'
import { careOperation, chainTarget, taskStart, waxed, waxing } from '@/test/workshopCareAccount'
import { careDependents, settleDependents, type CareRecords, type DependentChoice } from './careDependents'

const at = '2025-06-01T08:00:00Z'
const removed = { tasks: [waxing], series: [] }
const refill: ServiceEvent = {
  id: 'refill:sealant',
  operationId: 'refill',
  target: { kind: 'part', id: 'sealant' },
  at: waxed.at,
  order: 1,
  taskIds: [waxing.id],
}
const refillAction = { kind: 'refill', partId: 'sealant', parentId: 'wheel', volume: 30, unit: 'ml' } as const
const work = careOperation('refill', { kind: 'work', data: { actions: [{ ...refillAction, taskIds: [waxing.id] }] } })
const logged = careOperation('waxed-op', { at: waxed.at, data: { service: { event: { taskIds: [waxing.id] } } } })

function settle(choice: DependentChoice, records: Partial<CareRecords>) {
  const all: CareRecords = { events: [], points: [], operations: [], drifts: [], ...records }
  return settleDependents({
    removed,
    dependents: careDependents(removed, all),
    records: all,
    choice,
    at,
    readingText: () => '',
  })
}

describe('entries that depend on removed maintenance', () => {
  it.each(['keep', 'cancel'] as const)('never removes assembly work with its task (%s)', choice => {
    const result = settle(choice, { events: [refill], operations: [work] })
    expect(result.changes).toMatchObject([{ kind: 'work', supersedes: 'refill', data: { actions: [refillAction] } }])
    expect(result.changes[0].data).not.toHaveProperty('actions.0.taskIds.0')
    // Its log entry and the bookings on it end with the correction.
    expect(result.removedWork).toEqual([refill])
    expect(result.kept).toHaveLength(choice === 'cancel' ? 1 : 0)
  })

  it('keeps work that completed further tasks when the rest is removed', () => {
    const both = { ...waxed, id: 'both', operationId: 'both-op', taskIds: [waxing.id, 'cleaning'] }
    const bothWork = careOperation('both-op', { data: { service: { event: { taskIds: both.taskIds } } } })
    const result = settle('cancel', { events: [waxed, both], operations: [logged, bothWork] })
    expect(result.changes).toMatchObject([
      { kind: 'cancel', supersedes: 'waxed-op' },
      { kind: 'service', supersedes: 'both-op', data: { service: { event: { taskIds: ['cleaning'] } } } },
    ])
    expect(result.removedWork).toEqual([waxed])
    expect(result.kept).toEqual([both])
  })

  it('detaches a task from shared assembly work while retaining the other completed task and its bookings', () => {
    const shared = { ...refill, taskIds: [waxing.id, 'cleaning'] }
    const recorded = careOperation('refill', {
      kind: 'work',
      data: { actions: [{ ...refillAction, taskIds: ['cleaning'] }] },
      editData: { actions: [{ ...refillAction, taskIds: shared.taskIds }] },
    })
    const result = settle('keep', { events: [shared], operations: [recorded] })
    expect(result.changes).toMatchObject([
      { kind: 'work', supersedes: 'refill', data: { actions: [{ ...refillAction, taskIds: ['cleaning'] }] } },
    ])
    expect(result.removedWork).toEqual([])
  })

  it('detaches work taken over from older records without losing its source', () => {
    const legacy: ServiceEvent = { ...waxed, id: 'old', operationId: undefined, legacy: true, distanceM: 1200 }
    expect(settle('keep', { events: [legacy] }).changes).toMatchObject([
      {
        kind: 'service',
        at: waxed.at,
        data: {
          service: {
            event: { taskIds: [], description: waxing.name, distanceM: 1200 },
            legacy: { kind: 'gear_service_events', id: 'old' },
          },
        },
      },
    ])
  })

  it('releases a kept entry from an activity that has moved since', () => {
    const anchored = { ...logged, data: { ...logged.data, anchor: { activityId: 'ride-1', boundary: 'end' as const } } }
    const drifts = [
      { operationId: 'waxed-op', activityId: 'ride-1', boundary: 'end' as const, at: waxed.at, current: taskStart },
    ]
    const [change] = settle('keep', { events: [waxed], operations: [anchored], drifts }).changes
    expect(change).toMatchObject({ at: waxed.at, target: chainTarget })
    expect(change.data).toHaveProperty('anchor', undefined)
  })

  it('reports entries that cannot be changed', () => {
    const permanent = careOperation('waxed-op', { final: true })
    expect(settle('keep', { events: [waxed], operations: [permanent] })).toMatchObject({ changes: [], fixed: [waxed] })
  })
})
