import { describe, it, expect } from 'vitest'
import { gearSchema } from '@/lib/generatedGearSchema'
import { planApplication, staysEmpty } from './plan'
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
const bike = gearSchema.templates!.find(t => t.key === 'bike')!
const root = row('bike', 'bike')
const base = { ...common, template: bike, target: root, inventory: [] }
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
describe('Template application', () => {
  it('keeps an explicit empty remote selection when applying defaults', () => {
    const attributes = { 'bike.remote_functions': [] }
    const result = transfer({
      ...common,
      target: { kind: 'part', localRef: 'r' },
      identity: { typeKey: 'bike.handlebar_remote', name: 'R', attributes },
    })
    expect(result.attributes).toEqual(attributes)
  })
  it('declares new parts before one nested move, skipping empty positions', () => {
    const plan = planApplication(base, { wheel_front: { mode: 'new' }, 'wheel_front/tire': { mode: 'new' } })
    expect(plan.errors).toEqual([])
    expect(plan.changes.map(c => c.kind).slice(0, 4)).toEqual(['edit', 'create', 'create', 'move'])
    const [rootChange, wheel, tire, mount] = plan.changes
    expect(rootChange.data.identity).toMatchObject({ name: 'bike', templateKey: 'bike' })
    expect(wheel.data.identity).toMatchObject({ templateKey: 'bike.wheel' })
    expect(mount.data.moves).toEqual([
      { partId: wheel.target.localRef, gearId: 'bike', slot: 'wheel_front' },
      { partId: tire.target.localRef, parentId: wheel.target.localRef, slot: 'tire' },
    ])
    expect(plan.changes.filter(c => c.kind === 'create')).toHaveLength(2)
  })
  it('blocks orphaned child selections and conflicting projected positions', () => {
    expect(
      planApplication(base, { wheel_front: { mode: 'skip' }, 'wheel_front/tire': { mode: 'new' } }).errors,
    ).toContain('orphan')
    expect(
      planApplication(base, {
        wheel_front: { mode: 'new' },
        'wheel_front/tire': { mode: 'new' },
        tire_front: { mode: 'new' },
      }).errors,
    ).toContain('occupied')
  })
  it('keeps already installed parts and requires an explicit destination choice before replacing them', () => {
    const old = row('old', 'bike.tire', 'bike')
    old.at.slot = 'tire_front'
    const input = { ...base, inventory: [old] }
    expect(planApplication(input, {}).changes.some(c => c.kind === 'move')).toBe(false)
    const swap = planApplication(input, { tire_front: { mode: 'new', store: true } })
    expect(swap.changes.find(c => c.kind === 'move')?.data.moves).toContainEqual({ partId: 'old' })
  })
  it('offers the complete drivetrain and wheel, but a cassette only at the rear', () => {
    const attributes = {
      'bike.drivetrain_type': 'chain_derailleur',
      'bike.tire_setup': 'tubeless',
    }
    const picks = {
      '': { attributes },
      wheel_front: { mode: 'new' as const, attributes },
      wheel_rear: { mode: 'new' as const, attributes },
    }
    const offered = planApplication(base, picks)
      .nodes.filter(node => node.available === 'offered')
      .map(node => node.id)
    expect(offered).toEqual(expect.arrayContaining(['chainring', 'rear_derailleur', 'drivetrain', 'chain']))
    expect(offered).toEqual(expect.arrayContaining(['wheel_front/valve', 'wheel_front/spoke_nipple']))
    expect(offered).toContain('wheel_rear/cassette')
    expect(offered).not.toContain('wheel_front/cassette')

    const wheel = row('wheel', 'bike.wheel', 'bike')
    wheel.at.slot = 'wheel_front'
    const cassette = row('cassette', 'bike.cassette')
    const empty = planApplication({ ...base, inventory: [wheel] }, {})
    expect(empty.nodes.some(node => node.id === 'wheel_front/cassette')).toBe(false)
    cassette.at = { ...cassette.at, parentId: 'wheel', slot: 'cassette', free: false }
    const held = planApplication({ ...base, inventory: [wheel, cassette] }, {})
    expect(held.nodes.find(node => node.id === 'wheel_front/cassette')?.occupant).toBe(cassette)
  })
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
  it('keeps the order and decisions when fields, tasks and measurements are transferred together', () => {
    const source = row('old', 'bike.spoke')
    source.attributes = { quantity: 20, mystery: 'not transferable', serial_number: 'never copied' }
    source.care = {
      definitions: [
        task(7, 'inspect'),
        { ...task(1, 'once'), id: 'one-off', name: 'One-time work', oneOff: true },
        { ...task(1, 'also-once'), id: 'another-one-off', name: 'mystery', oneOff: true },
      ],
    } as WorkshopRow['care']
    const request: TransferInput = {
      ...input,
      source,
      slot: {
        ...input.slot!,
        attributeDefaults: { quantity: 32, 'personal.missing': 'unknown' },
        tasks: [
          ...input.slot!.tasks!,
          { key: 'clean', labels: { de: 'Reinigen', en: 'Clean' }, conditions: [{ metric: 'elapsed_days', limit: 9 }] },
        ],
        measurements: [
          {
            key: 'depth',
            labels: { de: 'Tiefe', en: 'Depth' },
            unitGroup: 'length',
            unit: 'mm',
            direction: 'decreasing',
          },
          {
            key: 'width',
            labels: { de: 'Breite', en: 'Width' },
            unitGroup: 'length',
            unit: 'mm',
            direction: 'increasing',
          },
        ],
      },
    }
    const draft = { sourceFields: ['quantity'], choices: { 'field:quantity': 'prior', 'task:inspect': 'prior' } }
    const original = structuredClone({ source, identity: request.identity, slot: request.slot, draft })
    const result = transfer(request, draft)
    expect(result.blocked).toBe(false)
    expect(result.attributes).toEqual({ quantity: 20 })
    expect(result.fields.map(item => [item.id, item.choice, item.options.map(o => o.origin)])).toEqual([
      ['field:quantity', 'prior', ['prior', 'template']],
    ])
    expect(result.tasks.map(item => [item.id, item.choice])).toEqual([
      ['task:inspect', 'prior'],
      ['task:clean', 'template'],
    ])
    expect(result.series.map(item => [item.id, item.choice])).toEqual([
      ['measure:depth', 'template'],
      ['measure:width', 'template'],
    ])
    expect(result.changes).toMatchObject([
      {
        kind: 'service',
        at,
        data: { service: { task: { key: 'inspect', conditions: [{ metric: 'elapsed_days', limit: 7 }] } } },
      },
      {
        kind: 'service',
        at,
        data: { service: { task: { key: 'clean', conditions: [{ metric: 'elapsed_days', limit: 9 }] } } },
      },
      { kind: 'service', at, data: { service: { series: { key: 'depth', unit: 'mm', direction: 'decreasing' } } } },
      { kind: 'service', at, data: { service: { series: { key: 'width', unit: 'mm', direction: 'increasing' } } } },
    ])
    expect(result.omitted).toEqual(['personal.missing', 'mystery', 'One-time work'])
    expect(result.links).toEqual([])
    expect(transfer(request, draft)).toEqual(result)
    expect({ source, identity: request.identity, slot: request.slot, draft }).toEqual(original)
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
  it('keeps an event-derived start open when replacing an imported rule', () => {
    const current = row('stock', 'bike.spoke')
    const imported = { ...task(6, 'inspect'), id: 'legacy:check', target: current.target }
    const incoming = { ...input, slot: undefined, existing: current, target: current.target }
    const draft = { choices: { 'task:inspect': 'prior' }, confirmed: ['task:inspect/prior/legacy:check'] }
    for (const startStated of [undefined, true]) {
      current.care = { definitions: [{ ...imported, startStated }] } as WorkshopRow['care']
      const result = transfer(incoming, draft)
      expect(result.blocked).toBe(false)
      expect(result.changes).toMatchObject([
        {
          data: {
            service: {
              legacy: { id: 'check' },
              task: { start: imported.start, startStated, unknownStart: startStated ? undefined : true },
            },
          },
        },
      ])
    }
  })
  it('never pairs a rule by display name', () => {
    const current = row('stock', 'bike.spoke')
    current.care = { definitions: [task(7)] } as WorkshopRow['care']
    expect(transfer({ ...input, slot: undefined, existing: current, target: current.target }, {}).blocked).toBe(true)
  })
})
describe('Rearranging occupied positions', () => {
  it('moves an already mounted tire to its new wheel without also claiming a direct position', () => {
    const tire = row('tire', 'bike.tire', 'bike')
    tire.at.slot = 'tire_front'
    const result = planApplication(
      { ...base, inventory: [tire] },
      { wheel_front: { mode: 'new' }, 'wheel_front/tire': { mode: 'existing', id: 'tire' } },
    )
    expect(result.errors).toEqual([])
    expect(result.changes.find(c => c.kind === 'move')?.data.moves).toContainEqual({
      partId: 'tire',
      parentId: result.changes[1].target.localRef,
      slot: 'tire',
    })
  })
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
describe('Intervals of the replaced part', () => {
  const old = row('old', 'bike.tire', 'bike')
  old.at.slot = 'tire_front'
  old.care = { definitions: [task(7)] } as WorkshopRow['care']
  const taken = (pick: { mode: 'new' | 'existing'; id?: string }, stock: WorkshopRow[] = []) => {
    const plan = planApplication({ ...base, inventory: [old, ...stock] }, { tire_front: { ...pick, store: true } })
    return plan.nodes.find(node => node.id === 'tire_front')?.transfer?.priorTasks
  }
  it('takes them over for a compatible part without a record of its own, as the part editor does', () => {
    expect(taken({ mode: 'new' })).toBe(true)
    const spare = row('spare', 'bike.tire')
    expect(taken({ mode: 'existing', id: 'spare' }, [spare])).toBe(true)
    const related = row('spare', gearSchema.componentTypes!.find(type => type.parentKey === 'bike.tire')!.key)
    expect(taken({ mode: 'existing', id: 'spare' }, [related])).toBe(true)
    const maintained = { ...spare, care: { definitions: [task(9)] } as WorkshopRow['care'] }
    expect(taken({ mode: 'existing', id: 'spare' }, [maintained])).toBe(false)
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
  it('requires confirmation only for an untracked closure and never registers a fill in isolation', () => {
    const setup = { ...base, template: gearSchema.templates!.find(v => v.key === 'bike.wheel')!, target: undefined }
    const picks = { '': { name: 'Spare' }, sealant: { mode: 'new' as const, volume: '45' } }
    const incomplete = planApplication(setup, { ...picks, tire: { mode: 'skip' } })
    expect(incomplete.errors).toContain('fill')
    expect(incomplete.changes).toEqual([])
    const plan = planApplication(setup, { ...picks, tire: { mode: 'new' }, rim_tape: { mode: 'new' } })
    expect(plan.errors).toEqual([])
    expect(plan.changes.find(c => c.kind === 'move')?.data.actions).toMatchObject([
      { kind: 'initialFill', volume: 45, unit: 'ml' },
    ])
    const comma = planApplication(setup, {
      ...picks,
      sealant: { mode: 'new', volume: '42,5' },
      tire: { mode: 'new' },
      rim_tape: { mode: 'new' },
    })
    expect(comma.changes.find(c => c.kind === 'move')?.data.actions).toMatchObject([
      { kind: 'initialFill', volume: 42.5 },
    ])
  })
})
describe('Starting positions', () => {
  it('starts the unconditional positions of new equipment as new parts but leaves existing equipment alone', () => {
    const template = gearSchema.templates!.find(v => v.key === 'bike')!
    const created = planApplication({ ...base, template, target: undefined }, { '': { name: 'Trail bike' } })
    const mode = (key: string) => created.nodes.find(node => node.id === key)?.mode
    expect(mode('frame')).toBe('new')
    expect(mode('fork')).toBe('new')
    // The tire comes with its wheel, not a second time next to it.
    expect(mode('wheel_front')).toBe('new')
    expect(mode('wheel_front/tire')).toBe('new')
    expect(mode('tire_front')).toBe('skip')
    expect(created.nodes.find(node => node.id === 'tire_front')?.within?.id).toBe('wheel_front/tire')
    // Conditional on a field that is still empty, and an alternative of another position.
    expect(mode('shock')).toBe('skip')
    expect(mode('chain')).toBe('skip')
    expect(created.nodes.filter(node => node.depth > 1 && node.mode === 'new').map(node => node.id)).toEqual([
      'wheel_front/tire',
      'wheel_rear/tire',
    ])
    const loose = planApplication(
      { ...base, template, target: undefined },
      { '': { name: 'Trail bike' }, wheel_front: { mode: 'skip' } },
    )
    expect(loose.nodes.find(node => node.id === 'tire_front')).toMatchObject({ mode: 'new', within: undefined })
    expect(created.errors).toEqual([])
    const kept = planApplication(
      { ...base, template, target: undefined },
      { '': { name: 'Trail bike' }, frame: { mode: 'skip' } },
    )
    expect(kept.nodes.find(node => node.id === 'frame')?.mode).toBe('skip')
  })
})
describe('Preserving existing items', () => {
  it('keeps a place taken directly on the equipment open to it and does not call it empty on the wheel', () => {
    const wheel = row('wheel', 'bike.wheel', 'bike')
    wheel.at.slot = 'wheel_front'
    const tire = row('tire', 'bike.tire', 'bike')
    tire.at.slot = 'tire_front'
    const plan = planApplication({ ...base, inventory: [wheel, tire] }, {})
    const node = (id: string) => plan.nodes.find(n => n.id === id)!
    expect(node('tire_front')).toMatchObject({ mode: 'keep', within: undefined })
    expect(staysEmpty(node('wheel_front/tire'))).toBe(false)
    // The list keeps the order of the template.
    expect(plan.nodes.filter(n => n.depth === 1).map(n => n.slot?.key)).toEqual(bike.slots?.map(slot => slot.key))
  })
  it('starts equipment that was just created without parts like new equipment', () => {
    const modes = (fresh: boolean) =>
      planApplication({ ...base, fresh }, {}).nodes.find(node => node.id === 'frame')?.mode
    expect([modes(true), modes(false)]).toEqual(['new', 'skip'])
  })
  it('does not apply a later personal field default to a part from stock', () => {
    const stock = row('spokes', 'bike.spoke')
    delete stock.identity!.attributes
    const plan = planApplication(
      {
        ...base,
        schema: { ...gearSchema, componentAttributeDefaults: { 'bike.spoke': { quantity: 20 } } },
        template: gearSchema.templates!.find(v => v.key === 'bike.wheel')!,
        target: undefined,
        inventory: [stock],
      },
      { '': { name: 'Spare' }, spoke: { mode: 'existing', id: 'spokes' } },
    )
    expect(plan.errors).toEqual([])
    expect(plan.changes.some(c => c.kind === 'edit' && c.target.id === 'spokes')).toBe(false)
  })
})
describe('Parts mounted without a position', () => {
  const brakeA = row('brakeA', 'bike.brake', 'bike')
  const brakeB = row('brakeB', 'bike.brake', 'bike')
  const input = { ...base, inventory: [brakeA, brakeB] }
  const node = (plan: ReturnType<typeof planApplication>, id: string) => plan.nodes.find(n => n.id === id)

  it('counts them as possibly filling an empty position of their type without placing them', () => {
    const plan = planApplication(input, {})
    for (const id of ['brake_front', 'brake_rear']) {
      expect(node(plan, id)?.unplaced.map(r => r.target.id)).toEqual(['brakeA', 'brakeB'])
      expect(node(plan, id)?.mode).toBe('skip')
      expect(node(plan, id)?.occupant).toBeUndefined()
    }
    expect(node(plan, 'wheel_front')?.unplaced).toEqual([])
    expect(plan.changes.some(c => c.kind === 'move')).toBe(false)
  })

  it('sees positions filled through an assembly, and maybe filled through one without a position', () => {
    const wheel = row('wheel', 'bike.wheel', 'bike')
    wheel.at = { ...wheel.at, slot: 'wheel_rear' }
    const tire = row('tire', 'bike.tire', 'bike')
    tire.at = { ...tire.at, parentId: 'wheel', slot: 'tire', position: 'tire_rear' }
    const placed = planApplication({ ...base, inventory: [wheel, tire] }, {})
    expect(node(placed, 'tire_rear')?.nested.map(r => r.target.id)).toEqual(['tire'])
    expect(node(placed, 'tire_rear')?.unplaced).toEqual([])
    expect(node(placed, 'tire_front')?.nested).toEqual([])
    expect(node(placed, 'tire_front')?.unplaced).toEqual([])
    // The wheel itself has no position: its tyre may fill either tyre position.
    const loose = { ...wheel, at: { ...wheel.at, slot: undefined } }
    const unknown = { ...tire, at: { ...tire.at, position: 'tire' } }
    const open = planApplication({ ...base, inventory: [loose, unknown] }, {})
    for (const id of ['tire_front', 'tire_rear']) {
      expect(node(open, id)?.nested).toEqual([])
      expect(node(open, id)?.unplaced.map(r => r.target.id)).toEqual(['tire'])
    }
  })

  it('keeps the other position open once one part is placed', () => {
    const plan = planApplication(input, { brake_front: { mode: 'existing', id: 'brakeA' } })
    expect(plan.errors).toEqual([])
    expect(node(plan, 'brake_rear')?.unplaced.map(r => r.target.id)).toEqual(['brakeB'])
    expect(plan.changes.find(c => c.kind === 'move')?.data.moves).toContainEqual({
      partId: 'brakeA',
      gearId: 'bike',
      slot: 'brake_front',
    })
  })
})

describe('Bike positions during template application', () => {
  const left = 'shift_lever_left'
  const slot = { key: left, componentType: 'bike.shift_lever', labels: { de: 'Schaltung links', en: 'Left shifter' } }
  it('only adds supplemental slots on request and does not change the stored layout', () => {
    const target = { ...root, bikeSlots: [slot] }
    const existing = row('lever', 'bike.trigger')
    const input = { ...base, target, inventory: [existing] }
    const fresh = planApplication({ ...input, fresh: true }, {})
    expect(fresh.nodes.find(n => n.id === left)?.mode).toBe('skip')
    const plan = planApplication(input, { [left]: { mode: 'existing', id: 'lever' } })
    expect(plan.errors).toEqual([])
    expect(plan.changes.find(c => c.kind === 'move')?.data.moves).toEqual([
      { partId: 'lever', gearId: 'bike', slot: left, bikePosition: left },
    ])
    expect(bike.slots.some(s => s.key === left)).toBe(false)
  })
  it('does not turn a matching free-text name into a documented side', () => {
    const target = { ...root, bikeSlots: [slot] }
    const unknown = row('unknown', 'bike.trigger', 'bike')
    unknown.at.slot = left
    const plan = planApplication({ ...base, target, inventory: [unknown] }, {})
    const place = plan.nodes.find(n => n.id === left)
    expect(place?.occupant).toBeUndefined()
    expect(place?.unplaced).toEqual([unknown])
  })
  it('requires a side on a custom slot regardless of its key and leaves the incumbent for the preview', () => {
    const template = { ...bike, key: 'personal.bike', slots: [{ ...slot, multiple: true }] }
    const incumbent = row('old', 'bike.shift_lever', 'bike')
    incumbent.at.slot = left
    const input = { ...base, template, inventory: [incumbent] }
    expect(planApplication(input, { [left]: { mode: 'new' } }).errors).toContain('chooseSide')
    const plan = planApplication(input, { [left]: { mode: 'new', bikePosition: 'shift_lever_right' } })
    expect(plan.errors).toEqual([])
    expect(plan.changes.find(c => c.kind === 'move')?.data.moves).toEqual([
      { partId: expect.any(String), gearId: 'bike', slot: left, bikePosition: 'shift_lever_right' },
    ])
  })
})

describe('Remote slots during template application', () => {
  const left = 'handlebar_remote_left'
  const right = 'handlebar_remote_right'
  const componentType = 'bike.handlebar_remote'
  const slot = { key: left, componentType, multiple: true, labels: { de: 'Fernbedienung links', en: 'Left remote' } }
  const target = { ...root, bikeSlots: [slot] }
  const inventory = ['one', 'two'].map(id => {
    const device = row(id, componentType, 'bike')
    device.at = { ...device.at, slot: left, bikePosition: left }
    device.care = { definitions: [task(7, 'inspect')] } as WorkshopRow['care']
    return device
  })
  it('records a changed or cleared selection with the installation alone', () => {
    const spare = row('spare', componentType)
    spare.identity!.attributes = { 'bike.remote_functions': ['seatpost'] }
    const input = { ...base, target, inventory: [spare] }
    for (const values of [[], ['fork']]) {
      const plan = planApplication(input, {
        [left]: { mode: 'existing', id: 'spare', attributes: { 'bike.remote_functions': values } },
      })
      expect(plan.errors).toEqual([])
      expect(plan.changes.some(c => c.kind === 'edit' && c.target.id === 'spare')).toBe(false)
      expect(plan.changes.find(c => c.kind === 'move')?.data.moves).toMatchObject([
        { partId: 'spare', remoteFunctions: values },
      ])
    }
  })
  it('keeps every remote and adds another without borrowing the first device’s maintenance', () => {
    const input = { ...base, target, inventory }
    const kept = planApplication(input, {}).nodes.find(node => node.id === left)!
    expect(kept.sharing).toEqual(inventory)
    expect(staysEmpty(kept)).toBe(false)
    expect(kept.occupant).toBeUndefined()
    const plan = planApplication(input, { [left]: { mode: 'new' } })
    expect(plan.errors).toEqual([])
    expect(plan.changes.filter(change => change.kind === 'service')).toEqual([])
    expect(plan.changes.find(change => change.kind === 'move')?.data.moves).toEqual([
      { partId: expect.any(String), gearId: 'bike', slot: left, bikePosition: left },
    ])
  })
  it('uses the explicitly chosen side on a personal bike slot and skips a remote slot on a wheel', () => {
    const template = { ...bike, key: 'personal.bike', slots: [slot] }
    const input = { ...base, template, target, inventory }
    expect(planApplication(input, { [left]: { mode: 'new' } }).errors).toContain('chooseSide')
    const plan = planApplication(input, { [left]: { mode: 'new', bikePosition: right } })
    expect(plan.errors).toEqual([])
    expect(plan.changes.find(change => change.kind === 'move')?.data.moves).toEqual([
      { partId: expect.any(String), gearId: 'bike', slot: left, bikePosition: right },
    ])
    const wheel = row('wheel', 'bike.wheel')
    const wrong = { ...template, gearType: undefined, componentType: wheel.typeKey }
    expect(planApplication({ ...input, target: wheel, template: wrong }, {}).nodes.some(node => node.id === left)).toBe(
      false,
    )
  })
})
