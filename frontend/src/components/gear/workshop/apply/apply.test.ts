import { describe, it, expect } from 'vitest'
import { gearSchema } from '@/lib/generatedGearSchema'
import { transfer } from './transfer'
import type { TransferInput } from './types'
import type { WorkshopRow, ServiceTask } from '@/api/workshop'

const at = '2026-03-19T13:00:00Z'
const common = { schema: gearSchema, at, language: 'en' as const, zone: 'Europe/Berlin' }
function row(id: string, typeKey: string, gearId?: string): WorkshopRow {
  const target = { kind: typeKey === 'bike' ? 'gear' : 'part', id }
  const location = { state: 'active' as const, gearId, active: true, free: !gearId, reminders: true }
  return {
    target,
    name: id,
    typeKey,
    at: location,
    today: location,
    totals: {},
    lifetime: {},
    review: 'none',
    identity: { name: id, typeKey, attributes: {}, definition: { target, typeKey } },
  }
}
const task = (limit: number, key?: string): ServiceTask => ({
  id: 'job',
  target: { kind: 'part', id: 'old' },
  key,
  name: 'Inspect',
  zone: common.zone,
  start: '2025-01-03T02:00:00Z',
  operationId: 'op',
  conditions: [{ metric: 'elapsed_days', limit }],
})
describe('Resolving defaults', () => {
  const previous = row('prior', 'bike.spoke')
  previous.attributes = { quantity: 20, serial_number: 'original' }
  previous.care = { definitions: [task(7, 'inspect')] } as WorkshopRow['care']
  const input: TransferInput = {
    ...common,
    source: previous,
    target: { kind: 'part', localRef: 'newPart' },
    identity: { name: 'Spokes', typeKey: 'bike.spoke' },
    copyIntervals: true,
    slot: {
      key: 'spoke',
      componentType: 'bike.spoke',
      attributeDefaults: { quantity: 32 },
      tasks: [{ key: 'inspect', labels: { de: 'Kontrolle' }, conditions: [{ metric: 'elapsed_days', limit: 14 }] }],
    },
  }
  it('resolves conflicting selected sources explicitly and starts new tasks when mounted', () => {
    const draft = { sourceFields: ['quantity'] }
    expect(transfer(input, draft).blocked).toBe(true)
    const result = transfer(input, { ...draft, choices: { 'field:quantity': 'prior', 'task:inspect': 'prior' } })
    expect(result.blocked).toBe(false)
    expect(result.attributes).toEqual({ quantity: 20 })
    expect(result.changes).toMatchObject([
      {
        kind: 'service',
        data: { service: { task: { key: 'inspect', start: at, conditions: [{ metric: 'elapsed_days', limit: 7 }] } } },
      },
    ])
  })
  it('counts a new task from the day it was last done', () => {
    const stock = {
      ...input,
      source: undefined,
      slot: undefined,
      template: { key: 'own', labels: { de: 'Eigene' }, slots: [], tasks: input.slot?.tasks },
    }
    const start = (lastDone: string) =>
      transfer(stock, { lastDone: { 'task:inspect': lastDone } }).changes.map(change => [
        change.at,
        (change.data.service as { task: { start: string } }).task.start,
      ])
    const day = new Date(Date.parse(at) - 40 * 86400000).toISOString().slice(0, 10)
    const [[changed, begins]] = start(day)
    expect(changed).toBe(begins)
    expect(Date.parse(at) - Date.parse(begins)).toBeGreaterThan(39 * 86400000)
    // Only a date somebody gave is a start of its own; other calendar days begin at the first mounting.
    const stated = (state: Parameters<typeof transfer>[1]) =>
      transfer(stock, state).changes.map(change => (change.data.service as { task: ServiceTask }).task.startStated)
    expect(stated({ lastDone: { 'task:inspect': day } })).toEqual([true])
    expect(stated({})).toEqual([undefined])
    // A day after the change cannot be when it was last done.
    expect(start('2999-01-01')).toEqual([[at, at]])
  })
  it('keeps target history when equal and requires confirmation for superseding a different rule', () => {
    const current = row('stock', 'bike.spoke')
    current.care = { definitions: [task(7, 'inspect')] } as WorkshopRow['care']
    const incoming = { ...input, slot: undefined, existing: current, target: current.target }
    expect(transfer(incoming, { choices: { 'task:inspect': 'prior' } }).changes).toHaveLength(0)
    current.care = { definitions: [task(6, 'inspect')] } as WorkshopRow['care']
    const draft = { choices: { 'task:inspect': 'prior' } }
    expect(transfer(incoming, draft).blocked).toBe(true)
    const result = transfer(incoming, { ...draft, confirmed: ['task:inspect/prior/job'] })
    expect(result.changes).toMatchObject([
      { kind: 'service', supersedes: 'op', at: task(6).start, data: { service: { task: { start: task(6).start } } } },
    ])
    // It was given for the old part's rule; the template's rule has to be confirmed by itself.
    const other = { ...incoming, slot: input.slot, copyIntervals: false }
    const template = { templateTasks: true, choices: { 'task:inspect': 'template' } }
    expect(transfer(other, { ...template, confirmed: ['task:inspect/prior/job'] }).blocked).toBe(true)
    expect(transfer(other, { ...template, confirmed: ['task:inspect/template/job'] }).blocked).toBe(false)
  })
  it('never pairs a rule by display name', () => {
    const current = row('stock', 'bike.spoke')
    current.care = { definitions: [task(7)] } as WorkshopRow['care']
    expect(transfer({ ...input, slot: undefined, existing: current, target: current.target }, {}).blocked).toBe(true)
  })
})
describe('Rearranging occupied positions', () => {
  it('makes the assignment explicit for a source task without a shared key and a new template task', () => {
    const source = row('old', 'bike.spoke')
    source.care = { definitions: [task(7)] } as WorkshopRow['care']
    const input = {
      ...common,
      source,
      target: { kind: 'part', localRef: 'newPart' },
      identity: { name: 'Spokes', typeKey: 'bike.spoke' },
      copyIntervals: true,
      slot: {
        key: 'spoke',
        componentType: 'bike.spoke',
        tasks: [{ key: 'inspect', labels: { de: 'Kontrolle' }, conditions: [{ metric: 'elapsed_days', limit: 14 }] }],
      },
    }
    expect(transfer(input).blocked).toBe(true)
    const merged = transfer(input, { links: { job: 'inspect' }, choices: { 'task:inspect': 'prior' } })
    expect(merged.blocked).toBe(false)
    expect(merged.changes).toMatchObject([{ data: { service: { task: { key: 'inspect', name: 'Inspect' } } } }])
  })
})
describe('Technical consent and fills', () => {
  it('reflects an explicit field transfer, and obeys a subsequent do-not-copy decision', () => {
    const source = row('old', 'bike.spoke')
    source.attributes = { quantity: 20 }
    const input = {
      ...common,
      source,
      target: { kind: 'part', localRef: 'newPart' },
      identity: { name: 'Spokes', typeKey: 'bike.spoke', attributes: { quantity: 32 } },
    }
    expect(transfer(input, { sourceFields: ['quantity'] }).attributes).toEqual({ quantity: 20 })
    expect(transfer(input, { sourceFields: ['quantity'], choices: { 'field:quantity': 'none' } }).attributes).toEqual({
      quantity: 32,
    })
  })
})
