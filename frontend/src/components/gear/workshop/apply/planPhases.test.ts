import { describe, expect, it } from 'vitest'
import type { WorkshopRow } from '@/api/workshop'
import { crankArmSides, gearSchema } from '@/lib/generatedGearSchema'
import type { Template } from '../catalog/model'
import { planApplication } from './plan'
import type { Application } from './types'

function row(id: string, typeKey: string): WorkshopRow {
  const target = { kind: typeKey === 'bike' ? 'gear' : 'part', id }
  const at = { state: 'stored' as const, active: true, free: true, reminders: true }
  return {
    target,
    name: id,
    typeKey,
    at,
    today: at,
    totals: {},
    lifetime: {},
    review: 'none',
    identity: { name: id, typeKey, attributes: {}, definition: { target, typeKey } },
  }
}
function application(template: Template, target?: WorkshopRow, inventory: WorkshopRow[] = []): Application {
  return {
    schema: gearSchema,
    at: '2026-03-19T13:00:00Z',
    language: 'en',
    zone: 'Europe/Berlin',
    template,
    target,
    inventory,
  }
}

describe('Template planning phases', () => {
  it('creates projected assemblies first but presents every node in template order', () => {
    const wheel: Template = {
      key: 'personal.wheel',
      componentType: 'bike.wheel',
      labels: { de: 'Laufrad', en: 'Wheel' },
      slots: [{ key: 'tire', componentType: 'bike.tire' }],
    }
    const bike: Template = {
      key: 'personal.bike',
      gearType: 'bike',
      labels: { de: 'Rad', en: 'Bike' },
      slots: [
        { key: 'front', componentType: 'bike.tire' },
        { key: 'wheel', componentType: 'bike.wheel', template: wheel.key, projects: { tire: 'front' } },
      ],
    }
    const input = application(bike, row('bike', 'bike'))
    input.schema = { ...gearSchema, templates: [...gearSchema.templates!, wheel] }
    const plan = planApplication(input, { wheel: { mode: 'new' }, 'wheel/tire': { mode: 'new' } })
    expect(plan.errors).toEqual([])
    expect(plan.nodes.map(n => [n.id, n.mode, n.target?.localRef, n.within?.id, n.standsIn])).toEqual([
      ['', 'keep', undefined, undefined, undefined],
      ['front', 'skip', undefined, 'wheel/tire', undefined],
      ['wheel', 'new', 'templatePart2', undefined, undefined],
      ['wheel/tire', 'new', 'templatePart3', undefined, true],
    ])
    expect(plan.changes.map(c => [c.kind, c.target.id ?? c.target.localRef])).toEqual([
      ['edit', 'bike'],
      ['create', 'templatePart2'],
      ['create', 'templatePart3'],
      ['move', 'templatePart2'],
      ['service', 'templatePart3'],
      ['service', 'templatePart3'],
    ])
    expect(plan.changes.find(c => c.kind === 'move')?.data.moves).toEqual([
      { partId: 'templatePart2', gearId: 'bike', slot: 'wheel' },
      { partId: 'templatePart3', parentId: 'templatePart2', slot: 'tire' },
    ])
  })

  it('retains ordered problems and suppresses all changes after an orphan and an invalid selection', () => {
    const template: Template = {
      key: 'personal.bike',
      gearType: 'bike',
      labels: { de: 'Rad', en: 'Bike' },
      slots: [
        { key: 'first', componentType: 'bike.tire' },
        { key: 'second', componentType: 'bike.tire' },
      ],
    }
    const input = { ...application(template, row('bike', 'bike')), at: 'invalid' }
    const plan = planApplication(input, {
      first: { mode: 'skip' },
      'first/child': { mode: 'new' },
      second: { mode: 'existing', id: 'missing' },
    })
    expect(plan.problems).toEqual([
      { code: 'time', nodes: [] },
      { code: 'orphan', nodes: ['first'] },
      { code: 'part', nodes: ['second'] },
    ])
    expect(plan.errors).toEqual(['time', 'orphan', 'part'])
    expect(plan.changes).toEqual([])
    expect(plan.nodes.map(n => n.id)).toEqual(['', 'first', 'second'])
  })

  it('keeps the second shared arm optional and avoids collisions with explicitly named positions', () => {
    const template: Template = {
      key: 'personal.crank',
      componentType: 'bike.crank_arms',
      labels: { de: 'Kurbel', en: 'Crank' },
      slots: [
        { key: 'arms', componentType: 'bike.crank_arm', multiple: true },
        { key: 'arms:2', componentType: 'bike.power_meter', multiple: true },
      ],
    }
    const input = { ...application(template, row('set', 'bike.crank_arms')), fresh: true }
    const before = structuredClone(input)
    const picks = { arms: { mode: 'new' as const, bikePosition: crankArmSides.left } }
    const plan = planApplication(input, picks)
    expect(plan.nodes.map(n => [n.id, n.mode])).toEqual([
      ['', 'keep'],
      ['arms', 'new'],
      ['arms:2:2', 'skip'],
      ['arms:2', 'new'],
    ])
    expect(plan.errors).toEqual([])
    expect(plan.changes.at(-1)?.data.moves).toEqual([
      { partId: 'templatePart2', parentId: 'set', slot: 'arms', bikePosition: crankArmSides.left },
      { partId: 'templatePart4', parentId: 'set', slot: 'arms:2' },
    ])
    expect(input).toEqual(before)
    expect(picks).toEqual({ arms: { mode: 'new', bikePosition: crankArmSides.left } })
  })

  it.each([false, true])('orders installation before the final layout edit (configured %s)', configured => {
    const template: Template = {
      key: 'personal.wheel',
      componentType: 'bike.wheel',
      labels: { de: 'Laufrad', en: 'Wheel' },
      slots: [{ key: 'tire', componentType: 'bike.tire', when: [{ ref: 'bike.tire_setup', values: ['tubeless'] }] }],
    }
    const target = row('wheel', 'bike.wheel')
    target.identity!.templateKey = configured ? template.key : undefined
    target.identity!.attributes = { 'bike.tire_setup': 'clincher' }
    const tire = row('tire', 'bike.tire')
    tire.at = { ...tire.at, parentId: 'wheel', free: false }
    const plan = planApplication(application(template, target, [tire]), {
      '': { attributes: { 'bike.tire_setup': 'tubeless' } },
      tire: { mode: 'existing', id: 'tire' },
    })
    expect(plan.errors).toEqual([])
    expect(plan.changes.map(c => c.kind)).toEqual(configured ? ['edit', 'move', 'edit'] : ['move', 'edit'])
    if (configured) expect(plan.changes[0].data.identity).toMatchObject({ attributes: {} })
    expect(plan.changes.at(-1)?.data.identity).toMatchObject({
      templateKey: template.key,
      attributes: { 'bike.tire_setup': 'tubeless' },
    })
    expect(plan.changes.find(c => c.kind === 'move')?.data.moves).toEqual([
      { partId: 'tire', parentId: 'wheel', slot: 'tire' },
    ])
  })

  it('shares a meter position without choosing an incumbent or inheriting its maintenance', () => {
    const target = row('arm', 'bike.crank_arm')
    const template: Template = {
      key: 'personal.arm',
      componentType: target.typeKey,
      labels: { de: 'Kurbelarm', en: 'Arm' },
      slots: [{ key: 'meter', componentType: 'bike.power_meter', multiple: true }],
    }
    const mounted = row('mounted', 'bike.power_meter')
    mounted.at = { ...mounted.at, parentId: 'arm', slot: 'meter', free: false }
    mounted.care = {
      definitions: [
        {
          id: 'previous-check',
          target: mounted.target,
          key: 'personal.check',
          name: 'Previous check',
          zone: 'Europe/Berlin',
          start: '2025-01-03T02:00:00Z',
          operationId: 'previous-operation',
          conditions: [{ metric: 'elapsed_days', limit: 7 }],
        },
      ],
    } as WorkshopRow['care']
    const spare = row('spare', mounted.typeKey)
    const input = application(template, target, [mounted, spare])
    const result = planApplication(input, { meter: { mode: 'existing', id: 'spare', decisions: { typeTasks: false } } })
    expect(result.errors).toEqual([])
    const node = result.nodes[1]
    expect(node.sharing).toEqual([mounted])
    expect(node.occupant).toBeUndefined()
    expect(node.existing).toBe(spare)
    expect(result.changes.find(c => c.kind === 'move')?.data.moves).toEqual([
      { partId: 'spare', parentId: 'arm', slot: 'meter' },
    ])
    expect(result.changes.filter(c => c.kind === 'service')).toEqual([])
  })
})
