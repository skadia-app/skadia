import { describe, expect, it } from 'vitest'
import type { WorkshopLocation, WorkshopRow } from '@/api/workshop'
import { gearSchema, type PartDefaults } from '@/lib/generatedGearSchema'
import { metadata, removalDisposition, targets, withType } from './catalog'
import { attachable } from './AttachPart'
import { suggestedSlot } from './placement'
import { occupancy } from './positions'
import {
  allowsIntent,
  initialDraft,
  planPart,
  retroactiveIntents,
  serializeIdentity,
  type EditorInput,
  type PartEditorIntent,
} from './plan'

function row(
  id: string,
  typeKey: string,
  location: Partial<WorkshopLocation> = {},
  attributes: Record<string, unknown> = {},
): WorkshopRow {
  const target = { kind: typeKey === 'bike' ? 'gear' : 'part', id }
  const at: WorkshopLocation = { state: 'mounted', active: true, free: false, reminders: true, ...location }
  const identity = { ...withType(gearSchema, typeKey), name: id, attributes }
  return {
    name: id,
    typeKey,
    attributes,
    review: 'none',
    target,
    identity: {
      ...identity,
      definition: { target, typeKey, template: gearSchema.templates?.find(t => t.key === typeKey) },
    },
    at,
    today: at,
    totals: {},
    lifetime: {},
  }
}

const bike = row('bike', 'bike', { state: 'active' })
const wheel = row('wheel', 'bike.wheel', { gearId: 'bike', slot: 'wheel_rear' })
const child = (id: string, type: string, slot: string, fields?: Record<string, unknown>) =>
  row(id, type, { gearId: 'bike', parentId: 'wheel', slot }, fields)
const fill = child('fill', 'bike.tubeless_sealant', 'sealant')
const tire = child('tire', 'bike.tire', 'tire')
const tape = child('tape', 'bike.rim_tape', 'rim_tape')
const spokes = child('set', 'bike.spoke', 'spoke', { quantity: 32 })
const cassette = child('cassette', 'bike.cassette', 'cassette')
const inventory = [wheel, tire, tape, spokes, cassette, fill]
const base: EditorInput = { at: '2026-03-01T10:00:00Z', inventory, equipment: [bike], intent: 'swap', row: wheel }
function make(input: EditorInput, override: Partial<ReturnType<typeof initialDraft>>) {
  return planPart(gearSchema, input, { ...initialDraft(gearSchema, input), ...override })
}

describe('Mount destinations', () => {
  it('offers a cassette the rear wheel and a stored wheel, but not the front wheel', () => {
    const front = row('front', 'bike.wheel', { gearId: 'bike', slot: 'wheel_front' })
    const stored = row('stored', 'bike.wheel', { free: true })
    const rows = [wheel, front, stored]
    const ids = (typeKey: string, source?: WorkshopRow) =>
      targets(gearSchema, [bike], rows, { typeKey }, source).map(target => target.target.id)
    expect(ids('bike.cassette')).toEqual(['bike', 'wheel', 'stored'])
    expect(ids('bike.tire')).toEqual(['bike', 'wheel', 'front', 'stored'])
    expect(ids('bike.cassette', row('old', 'bike.cassette', { parentId: 'front', slot: 'cassette' }))).toContain(
      'front',
    )
  })
  it('offers neither proposed nor rejected nor converted entries', () => {
    const review = (state: string) => ({ ...row(state, 'bike.wheel', { free: true }), review: state })
    const rows = ['pending_review', 'rejected', 'converted', 'confirmed'].map(review)
    const ids = targets(gearSchema, [], rows, { typeKey: 'bike.tire' }).map(target => target.target.id)
    expect(ids).toEqual(['confirmed'])
  })
})

describe('Part editor batches', () => {
  it('changes the wheel and moves its cassette at one boundary while the fill stays on the stored wheel', () => {
    const plan = make(base, {
      identity: { name: 'Spare', typeKey: 'bike.wheel', templateKey: 'bike.wheel' },
      children: { cassette: 'take' },
    })
    expect(plan.problem).toBeUndefined()
    expect(plan.changes.map(c => c.kind)).toEqual(['create', 'move'])
    expect(plan.changes[1].data.moves).toEqual(
      expect.arrayContaining([
        { partId: 'wheel' },
        { partId: 'newPart', gearId: 'bike', slot: 'wheel_rear' },
        { partId: 'cassette', parentId: 'newPart', slot: 'cassette' },
      ]),
    )
    expect(plan.actions).toEqual([])
  })
  it('cannot leave the fill unresolved when replacing tape', () => {
    const input = { ...base, row: tape }
    const identity = { name: 'Spare', typeKey: tape.typeKey }
    expect(make(input, { identity }).problem).toBe('fillChoice')
    const plan = make(input, {
      identity,
      fills: { fill: { choice: 'renew', volume: '0.09', unit: 'l', closed: true } },
    })
    expect(plan.problem).toBeUndefined()
    // Removed rim tape defaults to being discarded, so the old tape is retired.
    expect(plan.changes.map(c => c.kind)).toEqual(['create', 'create', 'move', 'status'])
    expect(plan.changes[3]).toEqual(
      expect.objectContaining({
        target: { kind: 'part', id: 'tape' },
        data: expect.objectContaining({ state: 'retired' }),
      }),
    )
    expect(plan.actions).toEqual(
      expect.arrayContaining([
        expect.objectContaining({ kind: 'renewFill', partId: 'fill', replacementPartId: 'newFill0' }),
        expect.objectContaining({ kind: 'initialFill', partId: 'newFill0', volume: 0.09, unit: 'l' }),
      ]),
    )
  })
  it('starts a fill renewed with its assembly as the same product as one renewed directly', () => {
    const sealant = { ...fill, identity: { ...fill.identity!, name: 'Rear sealant', brand: 'Acme', model: 'Seal 100' } }
    const input = { ...base, row: tape, inventory: [wheel, tire, tape, sealant] }
    const plan = make(input, {
      identity: { name: 'Spare', typeKey: tape.typeKey },
      fills: { fill: { choice: 'renew', volume: '90', closed: true } },
    })
    const renewed = plan.changes.find(c => c.target.localRef === 'newFill0')?.data.identity
    expect(renewed).toMatchObject({ name: 'Rear sealant', brand: 'Acme', model: 'Seal 100', condition: 'new' })
    const direct = make({ ...input, row: sealant }, {})
    expect(renewed).toEqual(direct.changes.find(c => c.kind === 'create')?.data.identity)
  })
  it('keeps previous counters on a partial repair and never treats a complete set as partial', () => {
    const input: EditorInput = { ...base, row: spokes, intent: 'work' }
    for (const count of ['0', '2.5', '33', '32']) expect(make(input, { count }).problem).toBeTruthy()
    const plan = make(input, { count: '2' })
    expect(plan.problem).toBeUndefined()
    expect(plan.changes.map(c => c.kind)).toEqual(['work'])
    expect(plan.actions).toEqual([
      expect.objectContaining({ partId: 'set', parentId: 'wheel', count: 2, kind: 'partialReplacement' }),
    ])
  })
  it('detaches a fill only as consumed while switching to a tube', () => {
    const plan = make({ ...base, row: fill }, { identity: { typeKey: 'bike.tube', name: 'Tube' } })
    expect(plan.problem).toBeUndefined()
    expect(plan.actions).toEqual([expect.objectContaining({ kind: 'discardFill', partId: 'fill' })])
    expect(plan.changes.at(-1)?.data.moves).toEqual(
      expect.arrayContaining([{ partId: 'fill' }, { partId: 'newPart', parentId: 'wheel', slot: 'tube' }]),
    )
    expect(make({ ...base, row: fill, intent: 'store' }, {}).problem).toBeTruthy()
  })
})
describe('Inventory and technical snapshots', () => {
  it('starts a new fill only on the matching closed assembly and links the purchase without a second posting', () => {
    const input: EditorInput = {
      ...base,
      intent: 'create',
      row: wheel,
      inventory: [wheel],
      equipment: [bike, row('bottle', 'bike.consumable.tire_sealant')],
    }
    const identity = { name: 'Sealant', typeKey: fill.typeKey }
    const main = { unit: 'l', volume: '0.09', purchaseGearId: 'bottle' }
    expect(make(input, { identity, fills: { main } }).problem).toBe('closure')
    const initial = make(input, { identity, fills: { main: { ...main, closed: true } } })
    expect(initial.problem).toBeUndefined()
    expect(initial.changes.map(c => c.kind)).toEqual(['create', 'move'])
    expect(initial.changes[1].data).toMatchObject({
      moves: [{ parentId: 'wheel', slot: 'sealant', partId: 'newPart' }],
      actions: [{ kind: 'initialFill', confirmedClosed: true, volume: 0.09, unit: 'l', purchaseGearId: 'bottle' }],
    })
    const comma = make(input, { identity, fills: { main: { ...main, volume: '0,09', closed: true } } })
    expect(comma.changes[1].data).toMatchObject({ actions: [{ kind: 'initialFill', volume: 0.09 }] })
    expect(make(input, { identity, fills: { main: { ...main, volume: '1.234,5', closed: true } } }).problem).toBe(
      'volume',
    )
    for (const volume of ['35', '46']) {
      const refill = make(
        { ...input, row: fill, inventory, intent: 'work' },
        { fills: { main: { ...main, unit: 'ml', volume } } },
      )
      expect(refill.problem).toBeUndefined()
      expect(refill.actions).toMatchObject([
        { kind: 'refill', partId: 'fill', parentId: 'wheel', volume: Number(volume), unit: 'ml' },
      ])
      expect(refill.changes.map(c => c.kind)).toEqual(['work'])
    }
  })
  it('takes a tire recorded on the bike along with its wheel unless told otherwise', () => {
    const outer = row('outer', 'bike.tire', { gearId: 'bike', slot: 'tire_rear' })
    const other = { ...row('other', 'bike', { state: 'active' }) }
    const input = { ...base, intent: 'transfer' as const, inventory: [wheel, outer], equipment: [bike, other] }
    const to = { parent: 'gear:other', slot: 'wheel_rear' }
    const plan = make(input, to)
    expect(plan.problem).toBeUndefined()
    expect(plan.companions.map(item => item.row.target.id)).toEqual(['outer'])
    expect(plan.changes[0].data.moves).toEqual([
      { partId: 'wheel', gearId: 'other', slot: 'wheel_rear' },
      { partId: 'outer', parentId: 'wheel', slot: 'tire' },
    ])
    expect(make(input, { ...to, children: { outer: 'stay' } }).changes[0].data.moves).toEqual([
      { partId: 'wheel', gearId: 'other', slot: 'wheel_rear' },
    ])
    // A tire recorded in the wheel already goes along.
    expect(make({ ...input, inventory }, to).companions).toEqual([])
  })
  it('keeps the position on another holder where it is free, else takes the only free one', () => {
    const other = row('other', 'bike', { state: 'active' })
    const plain = { ...other, identity: { ...other.identity!, definition: { target: other.target, typeKey: 'bike' } } }
    const suggest = (holder: WorkshopRow, typeKey: string, current: string | undefined, rows: WorkshopRow[] = []) =>
      suggestedSlot(gearSchema, holder, { typeKey }, occupancy([holder, ...rows]), current)
    for (const holder of [other, plain]) {
      expect(suggest(holder, 'bike.wheel', 'wheel_front')).toBe('wheel_front')
      expect(suggest(holder, 'bike.pedals', undefined)).toBe('pedals')
      expect(suggest(holder, 'bike.wheel', undefined)).toBe('')
      const taken = row('taken', 'bike.wheel', { gearId: 'other', slot: 'wheel_front' })
      expect(suggest(holder, 'bike.wheel', 'wheel_front', [taken])).toBe('wheel_rear')
    }
  })
  it('reparents a directly mounted tire when a new wheel occupies its projected position', () => {
    const direct = row('old', 'bike.tire', { slot: 'tire_front', gearId: 'bike' })
    const input: EditorInput = { ...base, intent: 'create', row: undefined, inventory: [direct], gearId: 'bike' }
    const plan = make(input, {
      identity: { typeKey: wheel.typeKey, name: 'Front', templateKey: wheel.typeKey },
      slot: 'wheel_front',
      children: { old: 'take' },
    })
    expect(plan.problem).toBeUndefined()
    expect(plan.changes[1].data.moves).toEqual([
      { partId: 'newPart', gearId: 'bike', slot: 'wheel_front' },
      { partId: 'old', parentId: 'newPart', slot: 'tire' },
    ])
  })
  it('keeps new identity and history data separate from copied settings', () => {
    const old = row('old', 'bike.spoke', { parentId: 'wheel', slot: 'spoke' }, { quantity: 32 })
    const replacement = row('new', 'bike.spoke', { state: 'stored', free: true }, { quantity: 24 })
    Object.assign(old.identity!, { serialNumber: '123', purchasedAt: '2026-01-02' })
    Object.assign(replacement.identity!, { serialNumber: '987' })
    const input: EditorInput = { ...base, row: old, inventory: [old, replacement, wheel] }
    const identity = { typeKey: old.typeKey, name: 'Fresh' }
    const fresh = make(input, { identity })
    expect(fresh.copyIntervals).toBe(true)
    expect(fresh.identity).toMatchObject({ attributes: {} })
    expect(fresh.identity?.serialNumber).toBeUndefined()
    // A stock part of the same kind takes over the position's intervals too, unless unticked.
    const reserve = make(input, { replacement: 'new' })
    expect(reserve.copyIntervals).toBe(true)
    expect(reserve.context.copyIntervals).toBe(true)
    expect(make(input, { replacement: 'new', copyIntervals: false }).copyIntervals).toBe(false)
    // One that was ridden before has its own state, so they are only offered.
    const ridden = { ...replacement, lifetime: { distance_m: { value: 1000 } } } as unknown as WorkshopRow
    const used = { ...input, inventory: [old, ridden, wheel] }
    expect(make(used, { replacement: 'new' }).copyIntervals).toBe(false)
    expect(make(used, { replacement: 'new', copyIntervals: true }).copyIntervals).toBe(true)
    expect(reserve.changes.map(c => c.kind)).toEqual(['move'])
    const copied = make(input, { replacement: 'new', copy: ['quantity'] })
    expect(copied.identity).toMatchObject({ serialNumber: '987', attributes: { quantity: 32 } })
    expect(copied.identity?.purchasedAt).toBeUndefined()
    expect(copied.changes.map(c => c.kind)).toEqual(['edit', 'move'])
  })
  it('keeps a serial number that was recorded as an attribute', () => {
    const recorded = row('old', 'bike.wheel', {}, { serial_number: ' W-1 ', material: 'carbon' })
    expect(metadata(recorded)).toMatchObject({ serialNumber: 'W-1', attributes: { material: 'carbon' } })
    expect(metadata(recorded).attributes).not.toHaveProperty('serial_number')
    expect(metadata({ ...recorded, identity: undefined }).serialNumber).toBe('W-1')
    const saved = serializeIdentity({ name: 'Rad', typeKey: 'bike.wheel', attributes: { serial_number: 'W-2' } })
    expect(saved).toMatchObject({ serialNumber: 'W-2', attributes: {} })
  })
  it('excludes descendant locations, occupied slots and retired or incompatible reserves', () => {
    const deeper = row('inner', 'bike.hub', { parentId: 'cassette' })
    const cycle = make({ ...base, intent: 'transfer', inventory: [...inventory, deeper] }, { parent: 'part:inner' })
    expect(cycle.problem).toBe('parent')
    expect(cycle.parents.some(r => r.target.id === 'inner')).toBe(false)
    const occupied = make(
      { ...base, intent: 'create', row: wheel },
      { identity: { name: 'Spare', typeKey: 'bike.tire' } },
    )
    expect(occupied.problem).toBe('occupied')
    expect(make(base, { replacement: 'fill' }).problem).toBeTruthy()
    expect(make(base, { identity: { typeKey: 'bike.spoke', name: 'Spoke' } }).problem).toBe('misfit')
  })
  it('allows the explicitly approved configuration change required to switch from tube to sealant', () => {
    const wheel = row(
      'wheel',
      'bike.wheel',
      { gearId: 'bike', slot: 'wheel_rear' },
      { 'bike.tire_setup': 'clincher_tube' },
    )
    const tube = child('tube', 'bike.tube', 'tube')
    const input: EditorInput = { ...base, row: tube, inventory: [wheel, tube, tire, tape] }
    const options = { identity: { name: 'Filling', typeKey: fill.typeKey }, fills: { main: { volume: '90' } } }
    expect(make(input, options).problem).toBe('setup')
    const plan = make(input, { ...options, setupConfirmed: true })
    expect(plan.problem).toBeUndefined()
    expect(plan.changes.map(c => c.kind)).toEqual(['create', 'edit', 'move', 'edit'])
    expect(plan.changes.at(-1)?.data.identity).toMatchObject({ attributes: { 'bike.tire_setup': 'tubeless' } })
  })
  it('uses the interval at the chosen time and leaves a set attached during storage', () => {
    const stored = make({ ...base, intent: 'store' }, {})
    expect(stored.changes[0].data.moves).toEqual([{ partId: 'wheel' }])
    expect(stored.actions).toEqual([])
    const retired = make({ ...base, row: spokes, intent: 'retire' }, {})
    expect(retired.changes.map(c => c.kind)).toEqual(['move', 'status'])
    const source = row('old', 'bike.tire', { state: 'retired' })
    const restored = make({ ...base, row: source, intent: 'reactivate' }, {})
    expect(restored.changes).toMatchObject([{ kind: 'status', data: { state: 'stored' } }])
  })
})
describe('Catalog-driven placements', () => {
  it.each(gearSchema.templates?.filter(t => t.gearType) ?? [])(
    'mounts and transfers a $key part using the offered slots',
    template => {
      const gear = (id: string): WorkshopRow => {
        const parent = row(id, 'bike', { state: 'active' })
        parent.typeKey = template.gearType!
        parent.identity!.definition.template = template
        return parent
      }
      const slot = template.slots[0]
      const input: EditorInput = {
        ...base,
        gearId: 'first',
        row: undefined,
        intent: 'create',
        equipment: [gear('first'), gear('second')],
        inventory: [],
      }
      const identity = { ...withType(gearSchema, slot.componentType), name: 'New' }
      const plan = make(input, { slot: slot.key, identity })
      expect(plan.problem).toBeUndefined()
      expect(plan.changes[1].data.moves).toEqual([{ partId: 'newPart', gearId: 'first', slot: slot.key }])
      const item = row('existing', slot.componentType, { gearId: 'first', slot: slot.key })
      const moved = make(
        { ...input, row: item, inventory: [item], intent: 'transfer' },
        { parent: 'gear:second', slot: slot.key },
      )
      expect(moved.problem).toBeUndefined()
      expect(moved.changes[0].data.moves).toEqual([{ partId: 'existing', gearId: 'second', slot: slot.key }])
    },
  )
  it('inherits the parent slot of a personal subtype and keeps that type on transfer', () => {
    const key = 'personal.seat'
    const schema = {
      ...gearSchema,
      componentTypes: [...(gearSchema.componentTypes ?? []), { key, labelDe: 'Custom', parentKey: 'watercraft.seat' }],
    }
    const craft = row('kayak', 'bike', { state: 'active' })
    craft.typeKey = 'watercraft.kayak'
    craft.identity!.definition.template = gearSchema.templates?.find(t => t.key === 'kayak')
    const seat = row('personal', key, { state: 'stored', free: true })
    const input: EditorInput = {
      ...base,
      row: seat,
      intent: 'transfer',
      gearId: 'kayak',
      inventory: [seat],
      equipment: [craft],
    }
    const plan = planPart(schema, input, initialDraft(schema, input))
    expect(plan.problem).toBeUndefined()
    expect(plan.changes).toMatchObject([
      { kind: 'move', target: seat.target, data: { moves: [{ partId: 'personal', slot: 'seat', gearId: 'kayak' }] } },
    ])
  })
  it('offers no position the configuration excludes and names that reason', () => {
    const hardtail = row('hardtail', 'bike', { state: 'active' }, { 'bike.frame_design': 'hardtail' })
    const shock = row('shock', 'bike.shock', { state: 'stored', free: true })
    const input: EditorInput = { ...base, row: shock, intent: 'transfer', gearId: 'hardtail', inventory: [shock] }
    const plan = make({ ...input, equipment: [hardtail] }, {})
    expect(plan.positions).toEqual([])
    expect(plan.problem).toBe('excluded')
    const open = row('hardtail', 'bike', { state: 'active' })
    expect(make({ ...input, equipment: [open] }, { setupConfirmed: true }).positions).toMatchObject([
      { slot: { key: 'shock' }, occupant: undefined },
    ])
  })
  it('places a part by the types recorded with it', () => {
    const part = row('recorded', 'personal.removed', { state: 'stored', free: true })
    part.identity!.definition.typePath = ['personal.removed', 'bike.chain']
    const plan = make({ ...base, row: part, intent: 'transfer', gearId: 'bike', inventory: [part] }, {})
    expect(plan.problem).toBeUndefined()
    expect(plan.changes[0].data.moves).toEqual([{ partId: 'recorded', gearId: 'bike', slot: 'chain' }])
  })
})

it('discards the contents of an open wheel without declaring a replacement or reusable reserve', () => {
  const plan = make({ ...base, row: fill }, { replacement: 'discard' })
  expect(plan.problem).toBeUndefined()
  expect(plan.changes).toMatchObject([
    {
      kind: 'move',
      target: fill.target,
      data: { moves: [{ partId: 'fill' }], actions: [{ kind: 'discardFill', partId: 'fill', parentId: 'wheel' }] },
    },
  ])
})

it('creates a reserve of the requested type without assigning a mount', () => {
  const input: EditorInput = { ...base, intent: 'create', row: undefined, initialTypeKey: 'bike.chain' }
  const draft = initialDraft(gearSchema, input)
  draft.identity.name = 'Reserve'
  const result = planPart(gearSchema, input, draft)
  expect(result.problem).toBeUndefined()
  expect(result.changes.map(c => c.kind)).toEqual(['create'])
  expect(result.context.typeKey).toBe('bike.chain')
})

describe('Stored assemblies', () => {
  const storedWheel = row('spareWheel', 'bike.wheel', { state: 'stored', free: true })
  const looseTire = row('looseTire', 'bike.tire', { state: 'stored', free: true })
  const looseChain = row('looseChain', 'bike.chain', { state: 'stored', free: true })
  const oldTire = row('oldTire', 'bike.tire', { state: 'retired', free: true })
  const stock = [storedWheel, looseTire, looseChain, oldTire, ...inventory]

  it('offers only free stored parts that fit the assembly and mounts the chosen one there', () => {
    const candidates = attachable(gearSchema, storedWheel, [bike], stock).map(part => part.target.id)
    expect(candidates).toContain('looseTire')
    expect(candidates).not.toContain('looseChain')
    expect(candidates).not.toContain('oldTire')
    expect(candidates).not.toContain('tire')
    const input: EditorInput = {
      ...base,
      intent: 'transfer',
      row: looseTire,
      inventory: stock,
      initialParent: 'part:spareWheel',
    }
    expect(initialDraft(gearSchema, input).parent).toBe('part:spareWheel')
    const plan = make(input, { slot: 'tire' })
    expect(plan.problem).toBeUndefined()
    expect(plan.changes[0].data.moves).toEqual([{ partId: 'looseTire', parentId: 'spareWheel', slot: 'tire' }])
  })

  it('starts a swap with another type when the switch was chosen directly', () => {
    const input: EditorInput = { ...base, row: fill, initialTypeKey: 'bike.tube' }
    expect(initialDraft(gearSchema, input).identity.typeKey).toBe('bike.tube')
    expect(initialDraft(gearSchema, { ...input, initialTypeKey: undefined }).identity.typeKey).toBe(fill.typeKey)
  })

  it('starts a renewed fill with the name, brand and model of the old one, but not a switch to another type', () => {
    const sealant = { ...fill, name: 'Rear sealant', brand: 'Acme', model: 'Seal 100' }
    sealant.identity = { ...sealant.identity!, name: sealant.name, brand: sealant.brand, model: sealant.model }
    const input: EditorInput = { ...base, row: sealant }
    expect(initialDraft(gearSchema, input).identity).toMatchObject({
      typeKey: fill.typeKey,
      name: 'Rear sealant',
      brand: 'Acme',
      model: 'Seal 100',
      condition: 'new',
    })
    const tube = initialDraft(gearSchema, { ...input, initialTypeKey: 'bike.tube' }).identity
    expect(tube).toMatchObject({ typeKey: 'bike.tube', name: '' })
    expect(tube.brand).toBeUndefined()
    // A part that is no fill starts empty when it is swapped.
    expect(initialDraft(gearSchema, { ...base, row: { ...tire, brand: 'Acme' } }).identity.brand).toBeUndefined()
  })

  it('detaches a part from a stored assembly without changing its state', () => {
    const onStored = row('storedTire', 'bike.tire', { state: 'stored', parentId: 'spareWheel', slot: 'tire' })
    const plan = make({ ...base, intent: 'store', row: onStored, inventory: [storedWheel, onStored] }, {})
    expect(plan.problem).toBeUndefined()
    expect(plan.changes).toMatchObject([{ kind: 'move', data: { moves: [{ partId: 'storedTire' }] } }])
  })
})

describe('Parts taken over without a position', () => {
  const legacyWheel = row('legacyWheel', 'bike.wheel', { gearId: 'bike' })
  const legacyTire = row('legacyTire', 'bike.tire', { gearId: 'bike', parentId: 'legacyWheel' })
  const spare = row('spare', 'bike.tire', { state: 'stored', free: true, active: false })
  const brakeA = row('brakeA', 'bike.brake', { gearId: 'bike' })
  const brakeB = row('brakeB', 'bike.brake', { gearId: 'bike' })
  const spareBrake = row('spareBrake', 'bike.brake', { state: 'stored', free: true, active: false })
  const stock = [legacyWheel, legacyTire, spare, brakeA, brakeB, spareBrake]

  it('gives a stock replacement the only position of its type in the same assembly', () => {
    const plan = make({ ...base, row: legacyTire, inventory: stock }, { replacement: 'spare' })
    expect(plan.problem).toBeUndefined()
    expect(plan.changes.find(c => c.kind === 'move')?.data.moves).toContainEqual({
      partId: 'spare',
      parentId: 'legacyWheel',
      slot: 'tire',
    })
  })

  it('asks for the position when front and rear both fit', () => {
    const input: EditorInput = { ...base, row: brakeA, inventory: stock }
    const open = make(input, { replacement: 'spareBrake' })
    expect(open.problem).toBe('slot')
    expect(open.positions.map(p => p.slot.key)).toEqual(['brake_front', 'brake_rear'])
    const chosen = make(input, { replacement: 'spareBrake', swapSlot: 'brake_rear' })
    expect(chosen.problem).toBeUndefined()
    expect(chosen.changes.find(c => c.kind === 'move')?.data.moves).toContainEqual({
      partId: 'spareBrake',
      gearId: 'bike',
      slot: 'brake_rear',
    })
  })
})

describe('Positions other parts hold', () => {
  const free = { state: 'stored' as const, free: true, active: false }
  const front = row('front', 'bike.brake', { gearId: 'bike', slot: 'brake_front' })
  const rear = row('rear', 'bike.brake', { gearId: 'bike', slot: 'brake_rear' })
  const loose = row('loose', 'bike.brake', { gearId: 'bike' })
  const spare = row('spare', 'bike.brake', free)
  const second = row('second', 'bike', { state: 'active' })
  const stock = [front, rear, loose, spare]
  const swap = (source: WorkshopRow, inventory = stock): EditorInput => ({
    ...base,
    row: source,
    inventory,
    equipment: [bike, second],
  })

  it('names what blocks the swap of a part without a position instead of asking for one', () => {
    const plan = make(swap(loose), { replacement: 'spare' })
    expect(plan.problem).toBe('occupied')
    expect(plan.occupied?.map(p => [p.slot.key, p.occupant?.name])).toEqual([
      ['brake_front', 'front'],
      ['brake_rear', 'rear'],
    ])
    // The way on: the part without a position replaces one of the others.
    const input = { ...swap(front), initialReplacement: 'loose' }
    const on = make(input, {})
    expect(on.problem).toBeUndefined()
    expect(on.changes[0].data.moves).toEqual([
      { partId: 'front' },
      { partId: 'loose', gearId: 'bike', slot: 'brake_front' },
    ])
  })

  it('keeps a position that was chosen before it was taken rather than moving on to the free one', () => {
    const plan = make(swap(loose, [front, loose, spare]), { replacement: 'spare', swapSlot: 'brake_front' })
    expect(plan.problem).toBe('occupied')
    expect(plan.occupied?.map(p => p.occupant?.name)).toEqual(['front'])
  })

  it('offers the old part only positions that are free after the swap', () => {
    const away = { replacement: 'spare', disposition: 'transfer' as const }
    const there = row('there', 'bike.brake', { gearId: 'second', slot: 'brake_front' })
    const inventory = [front, rear, spare, there]
    const open = make(swap(front, inventory), { ...away, parent: 'gear:second' })
    expect(open.departure?.positions.map(p => [p.slot.key, p.occupant?.name])).toEqual([
      ['brake_front', 'there'],
      ['brake_rear', undefined],
    ])
    expect(open.problem).toBeUndefined()
    expect(open.changes[0].data.moves).toContainEqual({ partId: 'front', gearId: 'second', slot: 'brake_rear' })
    const taken = make(swap(front, inventory), { ...away, parent: 'gear:second', slot: 'brake_front' })
    expect(taken.problem).toBe('departureOccupied')
    // The replacement takes the position the old part just left.
    const same = make(swap(front, inventory), { ...away, parent: 'gear:bike', slot: 'brake_front' })
    expect(same.problem).toBe('departureOccupied')
    expect(same.departure?.positions.map(p => p.occupant?.name)).toEqual(['spare', 'rear'])
  })

  it('gives the old part a position of its own when the other part of an exchange has none', () => {
    const other = row('other', 'bike.brake', { gearId: 'second' })
    const input = swap(front, [front, rear, other])
    const exchange = { replacement: 'other', disposition: 'exchange' as const }
    expect(make(input, exchange).problem).toBe('departure')
    const plan = make(input, { ...exchange, slot: 'brake_rear' })
    expect(plan.problem).toBeUndefined()
    expect(plan.changes[0].data.moves).toEqual([
      { partId: 'front', gearId: 'second', slot: 'brake_rear' },
      { partId: 'other', gearId: 'bike', slot: 'brake_front' },
    ])
  })
})

describe('Compatible choices', () => {
  const pedals = row('pedals', 'bike.pedals', { gearId: 'bike', slot: 'pedals' })
  const chain = row('chain', 'bike.chain', { gearId: 'bike', slot: 'chain' })
  const fork = row('fork', 'bike.fork', { gearId: 'bike', slot: 'fork' })
  const spareChain = row('spare-chain', 'bike.chain', { state: 'stored', free: true, active: false })
  const spareTire = row('spare-tire', 'bike.tire', { state: 'stored', free: true, active: false })
  const otherBike = row('other-bike', 'bike', { state: 'active' })
  const otherChain = row('other-chain', 'bike.chain', { gearId: 'other-bike', slot: 'chain' })
  const all = [wheel, tire, pedals, chain, fork, spareChain, spareTire, otherChain]

  it('mounts a part only on equipment or on an assembly with a position for its type', () => {
    const plan = make({ ...base, intent: 'transfer', row: spareTire, inventory: all, equipment: [bike] }, {})
    expect(plan.parents.map(p => p.target.id)).toEqual(['bike', 'wheel'])
    const chainPlan = make({ ...base, intent: 'transfer', row: spareChain, inventory: all, equipment: [bike] }, {})
    // The wheel holds a cassette but no chain; pedals and the fork hold nothing.
    expect(chainPlan.parents.map(p => p.target.id)).toEqual(['bike'])
    // A wheel taken over without a template but holding parts follows the catalog's wheel positions.
    const bare = {
      ...wheel,
      identity: { ...wheel.identity!, definition: { ...wheel.identity!.definition, template: undefined } },
    }
    const bareInventory = [bare, tire, spareChain, spareTire]
    const bareChain = make(
      { ...base, intent: 'transfer', row: spareChain, inventory: bareInventory, equipment: [bike] },
      {},
    )
    expect(bareChain.parents.map(p => p.target.id)).toEqual(['bike'])
    const bareTire = make(
      { ...base, intent: 'transfer', row: spareTire, inventory: bareInventory, equipment: [bike] },
      {},
    )
    expect(bareTire.parents.map(p => p.target.id)).toEqual(['bike', 'wheel'])
  })

  it('gives a part without a position a free position where it is, as a move to the same holder', () => {
    // The rear wheel holds its position; a wheel taken over without one can only take the front.
    const loose = row('loose-wheel', 'bike.wheel', { gearId: 'bike' })
    const inventory = [wheel, loose]
    const input: EditorInput = { ...base, intent: 'transfer', row: loose, inventory, initialParent: 'gear:bike' }
    const plan = make(input, {})
    expect(plan.positions.map(p => [p.slot.key, p.occupant?.name])).toEqual([
      ['wheel_front', undefined],
      ['wheel_rear', 'wheel'],
    ])
    expect(plan.problem).toBeUndefined()
    expect(plan.changes).toEqual([
      expect.objectContaining({
        kind: 'move',
        target: loose.target,
        data: expect.objectContaining({ moves: [{ partId: 'loose-wheel', gearId: 'bike', slot: 'wheel_front' }] }),
      }),
    ])
    // With every fitting position held, moving there is refused instead of mounting without a position.
    const front = row('front-wheel', 'bike.wheel', { gearId: 'bike', slot: 'wheel_front' })
    const full = make({ ...input, inventory: [wheel, front, loose] }, {})
    expect(full.problem).toBe('occupied')
    expect(full.occupied?.map(p => p.occupant?.name)).toEqual(['front-wheel', 'wheel'])
  })

  it('refuses a free-named position another part holds on a holder without a layout', () => {
    // Without a layout every named position still holds one part, so the server would refuse the second.
    const plain = (id: string) => {
      const r = row(id, 'bike', { state: 'active' })
      r.identity!.definition.template = undefined
      return r
    }
    const frame = plain('frame-holder')
    const mounted = row('chain-a', 'bike.chain', { gearId: 'frame-holder', slot: 'chain' })
    const spare = row('chain-b', 'bike.chain', { state: 'stored', free: true })
    const input: EditorInput = {
      ...base,
      intent: 'transfer',
      row: spare,
      inventory: [mounted, spare],
      equipment: [frame],
      initialParent: 'gear:frame-holder',
    }
    expect(make(input, { slot: 'chain' }).problem).toBe('occupied')
    expect(make(input, { slot: ' chain ' }).problem).toBe('occupied')
    // Another name, or none at all, stays a plain mount.
    expect(make(input, { slot: 'chain_spare' }).problem).toBeUndefined()
    expect(make(input, { slot: '' }).problem).toBeUndefined()
    // The part already there may keep its own position.
    expect(make({ ...input, row: mounted }, { slot: 'chain' }).problem).toBeUndefined()
    // A swapped-out part sent there is refused the same way.
    const old = row('chain-c', 'bike.chain', { gearId: 'bike', slot: 'chain' })
    const swap: EditorInput = { ...base, row: old, inventory: [old, mounted, spare], equipment: [bike, frame] }
    const away = { replacement: 'chain-b', disposition: 'transfer' as const, parent: 'gear:frame-holder' }
    expect(make(swap, { ...away, slot: 'chain' }).problem).toBe('departureOccupied')
    expect(make(swap, { ...away, slot: 'chain_spare' }).problem).toBeUndefined()
  })

  it('offers replacements of the same kind only, keeping free ones apart from mounted ones to exchange', async () => {
    const { acceptsReplacement } = await import('./catalog')
    const candidates = all.filter(p => acceptsReplacement(gearSchema, bike, chain, p)).map(p => p.target.id)
    expect(candidates).toEqual(['spare-chain', 'other-chain'])
    // A part without a position of the template: only the same kind replaces it.
    const headset = row('headset', 'bike.headset', { gearId: 'bike' })
    const spareHeadset = row('spare-headset', 'bike.headset', { state: 'stored', free: true, active: false })
    const unslotted = [...all, headset, spareHeadset].filter(p => acceptsReplacement(gearSchema, bike, headset, p))
    expect(unslotted.map(p => p.target.id)).toEqual(['spare-headset'])
  })

  it('names parts with number and place so that equal names stay apart', async () => {
    const { placedTitle } = await import('./fields')
    const rows = [bike, otherBike, wheel, { ...spareChain, number: 7 }]
    expect(placedTitle({ ...spareChain, number: 7 }, rows, 'In stock')).toBe('spare-chain #7 · In stock')
    expect(placedTitle(tire, rows, 'In stock')).toBe('tire · wheel')
    expect(placedTitle(otherChain, rows, 'In stock')).toBe('other-chain · other-bike')
    expect(placedTitle(bike, rows, 'In stock')).toBe('bike')
  })
})

it('reads opening balances typed with a decimal comma', () => {
  const input: EditorInput = { ...base, intent: 'create', row: undefined, inventory: [], equipment: [bike] }
  const plan = make(input, {
    identity: { name: 'Spare chain', typeKey: 'bike.chain' },
    parent: '',
    balances: { distance_m: '12,5', moving_time_s: '1,5', activity_count: '3' },
  })
  expect(plan.changes.find(change => change.kind === 'opening')?.data).toMatchObject({
    balances: { distance_m: 12500, moving_time_s: 5400, activity_count: 3 },
  })
})

describe('Removal default', () => {
  // The catalog marks rim tape as discarded on removal; storing stays possible.
  const discarded: PartDefaults = { behavior: 'reusable', removalDefault: 'retire' }
  const schema = {
    ...gearSchema,
    componentTypes: gearSchema.componentTypes?.map(type =>
      type.key === 'bike.rim_tape' ? { ...type, workshop: { ...type.workshop, ...discarded } } : type,
    ),
  }

  it('preselects discarding a removed part whose type says so', () => {
    expect(removalDisposition(schema, tape)).toBe('retire')
    expect(initialDraft(schema, { ...base, row: tape }).disposition).toBe('retire')
    expect(removalDisposition(schema, tire)).toBe('store')
    expect(initialDraft(schema, { ...base, row: tire }).disposition).toBe('store')
  })

  it('follows the current catalog rather than the defaults frozen with the part', () => {
    const frozen = {
      ...tape,
      identity: {
        name: tape.name,
        typeKey: tape.typeKey,
        definition: {
          target: tape.target,
          typeKey: tape.typeKey,
          defaults: { behavior: 'reusable', removalDefault: 'store' },
        },
      },
    } satisfies WorkshopRow
    expect(removalDisposition(schema, frozen)).toBe('retire')
    const kept = {
      ...gearSchema,
      componentTypes: gearSchema.componentTypes?.map(type =>
        type.key === 'bike.rim_tape' ? { ...type, workshop: { ...type.workshop, removalDefault: undefined } } : type,
      ),
    }
    const definition = { ...frozen.identity.definition, defaults: discarded }
    expect(removalDisposition(kept, { ...frozen, identity: { ...frozen.identity, definition } })).toBe('store')
  })

  it('retires the old tape by default and stores it when chosen', () => {
    const input = { ...base, row: tape }
    const identity = { name: 'Spare', typeKey: tape.typeKey }
    const statuses = (disposition?: 'store') => {
      const draft = {
        ...initialDraft(schema, input),
        identity,
        fills: { fill: { choice: 'renew' as const, volume: '0.09', unit: 'l', closed: true } },
      }
      const plan = planPart(schema, input, disposition ? { ...draft, disposition } : draft)
      expect(plan.problem).toBeUndefined()
      return plan.changes.filter(c => c.kind === 'status').map(c => [c.target, c.data])
    }
    expect(statuses()).toEqual([[{ kind: 'part', id: 'tape' }, expect.objectContaining({ state: 'retired' })]])
    expect(statuses('store')).toEqual([])
  })
})

describe('Fill amounts', () => {
  const lastRefill = { kind: 'refill' as const, partId: 'fill', parentId: 'wheel', at: '2026-02-01T10:00:00Z' }
  const filled: WorkshopRow = {
    ...fill,
    fill: { initialMl: 90, refilledMl: 60, lastRefill: { ...lastRefill, volume: 30, unit: 'ml', volumeMl: 30 } },
  }

  it('prefills a refill with the last refill and a renewal with the previous initial amount', () => {
    const inventory = [wheel, tire, tape, filled]
    expect(initialDraft(gearSchema, { ...base, inventory, row: filled, intent: 'work' }).fills).toEqual({
      main: { volume: '30', unit: 'ml' },
    })
    const renew = { ...base, inventory, row: filled, intent: 'swap' as const }
    expect(initialDraft(gearSchema, renew).fills).toEqual({ main: { volume: '90', unit: 'ml' } })
    const draft = initialDraft(gearSchema, renew)
    const plan = planPart(gearSchema, renew, { ...draft, identity: { ...draft.identity, name: 'Fresh sealant' } })
    expect(plan.problem).toBeUndefined()
    expect(plan.actions).toEqual(
      expect.arrayContaining([
        expect.objectContaining({ kind: 'renewFill', partId: 'fill' }),
        expect.objectContaining({ kind: 'initialFill', volume: 90, unit: 'ml' }),
      ]),
    )
  })

  it('keeps the unit the last refill was entered in and leaves unknown amounts empty', () => {
    const litres: WorkshopRow = {
      ...fill,
      fill: { refilledMl: 40, lastRefill: { ...lastRefill, volume: 0.04, unit: 'l', volumeMl: 40 } },
    }
    expect(initialDraft(gearSchema, { ...base, row: litres, intent: 'work' }).fills).toEqual({
      main: { volume: '0.04', unit: 'l' },
    })
    expect(initialDraft(gearSchema, { ...base, row: litres, intent: 'swap' }).fills).toEqual({})
    expect(initialDraft(gearSchema, { ...base, row: fill, intent: 'work' }).fills).toEqual({})
    expect(initialDraft(gearSchema, { ...base, row: tire, intent: 'swap' }).fills).toEqual({})
  })
})

describe('Identity codes and links', () => {
  const input: EditorInput = { ...base, intent: 'create', row: undefined, inventory: [], equipment: [bike] }
  const create = (identity: Partial<ReturnType<typeof initialDraft>['identity']>) =>
    make(input, { identity: { name: 'Spare chain', typeKey: 'bike.chain', ...identity }, parent: '' })

  it('sends codes and cleaned links with the identity', () => {
    const plan = create({
      attributes: { gtin: '4006381333931', manufacturer_part_number: ' CN-116 ' },
      links: [{ url: ' https://shop.example/chain ', label: ' ' }, { url: '' }],
    })
    expect(plan.problem).toBeUndefined()
    expect(plan.changes[0].data).toMatchObject({
      identity: {
        attributes: { gtin: '4006381333931', manufacturer_part_number: 'CN-116' },
        links: [{ url: 'https://shop.example/chain' }],
      },
    })
    expect(create({ links: [{ url: '' }] }).changes[0].data).toMatchObject({ identity: { links: undefined } })
  })

  it('refuses invalid codes and links', () => {
    expect(create({ attributes: { gtin: '4006381333932' } }).problem).toBe('codes')
    expect(create({ links: [{ url: 'javascript:alert(1)' }] }).problem).toBe('links')
    expect(create({ links: [{ url: '', label: 'Shop' }] }).problem).toBe('links')
  })
})

describe('Changes a part takes', () => {
  const intents: PartEditorIntent[] = ['edit', 'swap', 'transfer', 'store', 'retire', 'reactivate', 'work']
  const at = (part: WorkshopRow, location: Partial<WorkshopLocation>) => ({ ...part, at: { ...part.at, ...location } })
  const gone = { gearId: undefined, parentId: undefined, slot: undefined, free: true }
  it.each([
    ['a mounted part', tire, ['edit', 'swap', 'transfer', 'store', 'retire', 'work']],
    ['a stored part', at(tire, { ...gone, state: 'stored' }), ['edit', 'transfer', 'retire']],
    ['a part whose place is unknown', at(tire, { ...gone, free: false }), ['edit', 'transfer', 'store', 'retire']],
    ['a retired part', at(tire, { ...gone, state: 'retired' }), ['edit', 'reactivate']],
    ['a used-up part', at(tire, { ...gone, state: 'consumed' }), ['edit']],
    ['a fill', fill, ['edit', 'swap', 'work']],
  ])('names the same changes for %s that the plan accepts', (_, row, expected) => {
    expect(intents.filter(intent => allowsIntent(gearSchema, row, intent))).toEqual(expected)
    expect(intents.filter(intent => make({ ...base, row, intent }, {}).problem !== 'unavailable')).toEqual(expected)
  })
  it('records work in the past only where the kind of part takes it', () => {
    expect(retroactiveIntents(gearSchema, fill)).toEqual(['swap', 'work', 'edit'])
    expect(retroactiveIntents(gearSchema, tire)).toEqual(['swap', 'transfer', 'store', 'retire', 'edit'])
  })
})

describe('Bike mounting positions', () => {
  const shifters = ['shift_lever_left', 'shift_lever_right'].map(key => ({ key, componentType: 'bike.shift_lever' }))
  const bearings = ['crank_arms', 'bottom_bracket'].map(key => ({ key, componentType: 'bike.' + key }))
  const standard = { ...bike, bikeSlots: [...shifters, ...bearings] }
  const bar = { ...row('bar', 'bike.handlebar', { state: 'stored', free: true }), bikeSlots: shifters }
  const frame = { ...row('frame', 'bike.frame', { state: 'stored', free: true }), bikeSlots: bearings }
  const create: EditorInput = {
    ...base,
    intent: 'create',
    row: undefined,
    gearId: 'bike',
    equipment: [standard],
    inventory: [bar, frame],
  }
  const identity = { typeKey: 'bike.trigger', name: 'Trigger' }
  const right = 'shift_lever_right'
  const left = 'shift_lever_left'
  it('requires a side even with only one vacancy and passes an occupied choice to review without removing anything', () => {
    const mounted = row('held', 'bike.shift_lever', { gearId: 'bike', slot: right, bikePosition: right })
    const input = { ...create, inventory: [mounted] }
    expect(make(input, { identity }).problem).toBe('slot')
    const plan = make(input, { identity, slot: right })
    expect(plan.problem).toBeUndefined()
    expect(plan.changes.at(-1)?.data.moves).toEqual([
      { partId: 'newPart', gearId: 'bike', slot: right, bikePosition: right },
    ])
  })
  it('shows an indirect occupant by its documented side even without a local slot', () => {
    const mounted = row('held', 'bike.shift_lever', { gearId: 'bike', parentId: 'bar', bikePosition: right })
    const freeText = row('other', 'bike.brake_lever', { gearId: 'bike', slot: left })
    const attached = { ...bar, at: { ...bar.at, gearId: 'bike', free: false } }
    const plan = make({ ...create, inventory: [mounted, freeText, attached] }, { identity, slot: right })
    expect(plan.positions.map(p => p.occupant?.name)).toEqual([undefined, 'held'])
    expect(plan.problem).toBeUndefined()
  })
  it('fits all shifters on an empty stored handlebar even without a saved layout, leaving other parts unchanged', () => {
    for (const typeKey of ['bike.trigger', 'bike.shift_brake_lever', 'bike.shift_lever']) {
      const plan = make(create, {
        parent: 'part:bar',
        identity: { ...identity, typeKey, attributes: { 'position.left_right': 'left' } },
      })
      expect(plan.problem).toBeUndefined()
      expect(plan.changes.at(-1)?.data.moves).toEqual([
        { partId: 'newPart', parentId: 'bar', slot: left, bikePosition: left },
      ])
      expect(plan.parents).toEqual([standard, bar])
    }
    const brake = row('brake', 'bike.brake_lever', { free: true })
    const trigger = row('trigger', 'bike.trigger', { free: true })
    expect(attachable(gearSchema, bar, [standard], [bar, brake, trigger])).toEqual([trigger])
    expect(make(create, { identity: { ...identity, typeKey: brake.typeKey }, parent: 'part:bar' }).problem).toBe(
      'parent',
    )
  })
  it('offers the crankset and bottom bracket separately on a stored frame or an old bike without a template', () => {
    const gear = { ...standard, identity: undefined }
    for (const { key, componentType } of bearings) {
      const plan = make({ ...create, equipment: [gear] }, { identity: { name: key, typeKey: componentType } })
      expect(plan.problem).toBeUndefined()
      expect(plan.parents).toEqual([gear, frame])
      expect(plan.changes.at(-1)?.data.moves).toEqual([
        { partId: 'newPart', gearId: 'bike', slot: key, bikePosition: key },
      ])
    }
  })
  it('accepts a frozen subtype on a personal assembly but never guesses its side from the local key', () => {
    const holder = row('holder', 'bike.wheel', { free: true })
    holder.identity!.definition.template = {
      key: 'personal.holder',
      labels: { de: 'Eigener Träger', en: 'Custom holder' },
      componentType: holder.typeKey,
      slots: [{ key: right, componentType: 'bike.trigger', multiple: true }],
    }
    const sub = row('sub', 'personal.trigger', { free: true })
    sub.identity!.definition.typePath = [sub.typeKey, 'bike.trigger']
    const input: EditorInput = {
      ...create,
      row: sub,
      intent: 'transfer',
      initialParent: 'part:holder',
      inventory: [sub, holder],
    }
    expect(make(input, { slot: right }).problem).toBe('slot')
    const plan = make(input, { bikePosition: left })
    expect(plan.problem).toBeUndefined()
    expect(plan.changes.at(-1)?.data.moves).toEqual([
      { partId: 'sub', parentId: 'holder', slot: right, bikePosition: left },
    ])
    expect(make({ ...input, row: row('lever', 'bike.shift_lever') }, { slot: right, bikePosition: left }).problem).toBe(
      'parent',
    )
  })
  it('never borrows a foreign catalog template or uses a free slot on a personal layout', () => {
    const personal = row('bike', 'bike')
    personal.identity!.definition.template = {
      key: 'personal.custom',
      labels: { de: 'Eigene Vorlage' },
      gearType: 'bike',
      slots: [],
    }
    expect(make({ ...create, equipment: [personal] }, { identity, slot: left }).problem).toBe('parent')
    expect(make(create, { identity, parent: 'part:frame', slot: 'custom' }).problem).toBe('parent')
  })
  it('respects disabled and omitted positions even when a personal carrier still has a fitting slot', () => {
    const holder = row('holder', 'bike.handlebar', { gearId: 'bike', slot: 'bar' }, { style: 'flat' })
    holder.identity!.definition.template = {
      key: 'personal.holder',
      labels: { de: 'Lenker' },
      componentType: holder.typeKey,
      slots: [
        { key: 'omitted', componentType: 'bike.trigger' },
        { key: 'disabled', componentType: 'bike.trigger', when: [{ ref: 'style', values: ['drop'] }] },
        { key: 'neutral', componentType: 'bike.trigger' },
      ],
    }
    const owner = row('bike', 'bike')
    owner.identity!.definition.template = {
      key: 'personal.bike',
      labels: { de: 'Rad' },
      gearType: 'bike',
      slots: [{ key: 'bar', componentType: holder.typeKey, omits: ['omitted'] }],
    }
    const plan = make(
      { ...create, inventory: [holder], equipment: [owner] },
      {
        identity,
        parent: 'part:holder',
        bikePosition: left,
      },
    )
    expect(plan.positions.map(p => p.slot.key)).toEqual(['neutral'])
    expect(plan.problem).toBeUndefined()
  })
  it('leaves handlebar children for the joint preview', () => {
    const mounted = row('mounted', 'bike.handlebar', { gearId: 'bike', slot: 'handlebar' })
    const lever = row('lever', 'bike.shift_lever', {
      parentId: 'mounted',
      gearId: 'bike',
      slot: left,
      bikePosition: left,
    })
    const plan = make({ ...base, row: mounted, inventory: [mounted, lever, bar] }, { replacement: 'bar' })
    expect(plan.problem).toBeUndefined()
    expect(plan.children).toEqual([])
    expect(plan.changes.at(-1)?.data.moves).toEqual([
      { partId: 'mounted' },
      { partId: 'bar', gearId: 'bike', slot: 'handlebar' },
    ])
  })
  it('defers unresolved lever and pair decisions while swapping between shifter types', () => {
    const old = row('old', 'bike.shift_brake_lever', { gearId: 'bike', slot: 'shift_lever' }, { quantity: 2 })
    const next = row('next', 'bike.trigger', { free: true }, { 'position.left_right': 'left' })
    const swap = { ...base, row: old, equipment: [standard], inventory: [old, next] }
    const plan = make(swap, { replacement: 'next', swapSlot: right })
    expect(plan.problem).toBeUndefined()
    expect(plan.changes.at(-1)?.data.moves).toEqual([
      { partId: 'next', gearId: 'bike', slot: right, bikePosition: right },
    ])
  })
  it('exchanges the two documented sides even when the shifter types differ', () => {
    const old = row('old', 'bike.trigger', { parentId: 'bar', slot: left, bikePosition: left })
    const next = row('next', 'bike.shift_lever', { gearId: 'bike', slot: right, bikePosition: right })
    const plan = make(
      { ...base, row: old, equipment: [standard], inventory: [bar, old, next] },
      {
        replacement: 'next',
        disposition: 'exchange',
      },
    )
    expect(plan.problem).toBeUndefined()
    expect(plan.changes.at(-1)?.data.moves).toEqual([
      { partId: 'old', gearId: 'bike', slot: right, bikePosition: right },
      { partId: 'next', parentId: 'bar', slot: left, bikePosition: left },
    ])
  })
})
