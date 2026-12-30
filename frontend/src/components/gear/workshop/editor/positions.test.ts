import { describe, expect, it } from 'vitest'
import type { WorkshopLocation, WorkshopRow } from '@/api/workshop'
import { crankArmSides, gearSchema, remoteSides, shifterSides, type WorkshopTemplate } from '@/lib/generatedGearSchema'
import { planApplication } from '../apply/plan'
import { fromInventory, sources } from '../catalog/capture'
import { validate } from '../catalog/validate'
import { historyEvents } from '../history/historyEvents'
import { hasReviewPosition, reviewPosition } from '../review/reviewPosition'
import { allowsTemplatePart, targets } from './catalog'
import { attachable } from './AttachPart'
import { meterSide } from './bikePositions'
import { initialDraft, planPart, type EditorInput } from './plan'
import { occupancy } from './positions'

function row(id: string, typeKey: string, place: Partial<WorkshopLocation>, layout = true): WorkshopRow {
  const target = { kind: typeKey === 'bike' ? 'gear' : 'part', id }
  const at: WorkshopLocation = { state: 'mounted', active: true, free: false, reminders: true, ...place }
  const template: WorkshopTemplate | undefined = layout ? gearSchema.templates?.find(t => t.key === typeKey) : undefined
  const definition = { target, typeKey, template }
  const identity = { name: id, typeKey, definition }
  return { name: id, typeKey, review: 'none', target, at, today: at, totals: {}, lifetime: {}, identity }
}

describe('occupancy', () => {
  const bike = row('bike', 'bike', { state: 'active' })
  const wheel = row('wheel', 'bike.wheel', { gearId: 'bike', slot: 'wheel_front' })
  const tire = row('tire', 'bike.tire', { gearId: 'bike', parentId: 'wheel', slot: 'tire' })
  const tube = row('tube', 'bike.tube', { gearId: 'bike', parentId: 'wheel', slot: 'tube' })

  it('names the part at a position, however its name was typed, unless it leaves', () => {
    expect(occupancy([bike, wheel])(bike, ' wheel_front ')?.name).toBe('wheel')
    expect(occupancy([bike, wheel])(bike, 'wheel_rear')).toBeUndefined()
    expect(occupancy([bike, wheel], ['wheel'])(bike, 'wheel_front')).toBeUndefined()
  })

  it('counts a part of a mounted wheel at the position it has on the bike, and the other way round', () => {
    expect(occupancy([bike, wheel, tire])(bike, 'tire_front')?.name).toBe('tire')
    expect(occupancy([bike, wheel, tire])(bike, 'tire_rear')).toBeUndefined()
    // With the wheel its tire leaves as well.
    expect(occupancy([bike, wheel, tire], ['wheel'])(bike, 'tire_front')).toBeUndefined()
    const direct = row('direct', 'bike.tire', { gearId: 'bike', slot: 'tire_front' })
    expect(occupancy([bike, wheel, direct])(wheel, 'tire')?.name).toBe('direct')
  })

  it('lets only one of several alternatives be used', () => {
    expect(occupancy([bike, wheel, tube])(wheel, 'sealant')?.name).toBe('tube')
    expect(occupancy([bike, wheel, tube])(wheel, 'tire')).toBeUndefined()
  })

  it('takes several parts where the layout allows it', () => {
    const slot = { key: 'bag', componentType: 'bike.bag', multiple: true }
    const holder = row('holder', 'bike', { state: 'active' }, false)
    const labels = { de: 'Halter', en: 'Holder' }
    Object.assign(holder.identity!.definition, { template: { key: 'holder', labels, slots: [slot] } })
    const bag = row('bag', 'bike.bag', { gearId: 'holder', slot: 'bag' }, false)
    expect(occupancy([holder, bag])(holder, 'bag')).toBeUndefined()
  })

  it('holds one part at each name without a layout', () => {
    const plain = row('plain', 'bike', { state: 'active' }, false)
    const chain = row('chain', 'bike.chain', { gearId: 'plain', slot: 'chain' })
    expect(occupancy([plain, chain])(plain, 'chain')?.name).toBe('chain')
    expect(occupancy([plain, chain])(plain, 'spare')).toBeUndefined()
    expect(occupancy([plain, chain])(plain, '')).toBeUndefined()
  })
})

describe('Cranksets, arms and meters', () => {
  const { left, right } = crankArmSides
  const at = '2026-03-01T10:00:00Z'
  const stored = { state: 'stored' as const, free: true }
  const armType = 'bike.crank_arm'
  const bike = {
    ...row('bike', 'bike', { state: 'active' }),
    bikeSlots: [{ key: 'crank_arms', componentType: 'bike.crank_arms' }],
  }
  const crank = {
    ...row('set', 'bike.crank_arms', stored),
    bikeSlots: [left, right].map(key => ({ key, componentType: armType })),
  }
  const mounted = { parentId: 'set', slot: left, bikePosition: left }
  const old = row('old', armType, mounted)
  const spare = row('spare', armType, stored)
  const meter = row('meter', 'bike.power_meter', { parentId: 'old' })
  const direct = row('direct', meter.typeKey, { parentId: 'set' })
  const inventory = [crank, old, spare, meter, direct]
  function plan(input: Partial<EditorInput>, change: Partial<ReturnType<typeof initialDraft>>) {
    const base: EditorInput = { at, inventory, equipment: [bike], intent: 'transfer', row: spare, ...input }
    return planPart(gearSchema, base, { ...initialDraft(gearSchema, base), ...change })
  }
  it('requires an immediate crankset and a side even with only one vacancy, and keeps the integrated meter optional', () => {
    const dest = { parent: 'part:set' }
    const unknown = plan({}, dest)
    expect(unknown.parents).toEqual([crank])
    expect(unknown.positions.map(p => p.occupant)).toEqual([old, undefined])
    expect(unknown.problem).toBe('slot')
    const attributes = { 'position.left_right': 'right', 'bike.integrated_power_meter': false }
    const result = plan(
      { intent: 'create', row: undefined },
      { ...dest, identity: { name: 'Arm', typeKey: armType, attributes } },
    )
    expect(result.problem).toBeUndefined()
    expect(result.changes.map(c => c.kind)).toEqual(['create', 'move'])
    expect(result.changes[0].data.identity).toMatchObject({ attributes })
    expect(result.changes[1].data.moves).toEqual([
      { partId: 'newPart', parentId: 'set', slot: right, bikePosition: right },
    ])
    expect(allowsTemplatePart(gearSchema, { gearType: 'bike' }, armType)).toBe(false)
    expect(allowsTemplatePart(gearSchema, { componentType: crank.typeKey }, armType)).toBe(true)
  })
  it('offers empty carriers, including a stored arm, and keeps a free meter mount when only arm slots exist', () => {
    const custom = row('custom', crank.typeKey, stored)
    custom.identity!.definition.template = {
      key: 'personal.set',
      labels: { de: 'Set' },
      componentType: crank.typeKey,
      slots: [{ key: left, componentType: armType, multiple: true }],
    }
    const available = targets(gearSchema, [bike], [crank, spare, custom], meter)
    expect(available).toEqual([bike, crank, spare, custom])
    const loose = row('loose', meter.typeKey, stored)
    expect(attachable(gearSchema, custom, [], [custom, loose])).toEqual([loose])
    expect(hasReviewPosition(gearSchema, meter, reviewPosition(gearSchema, custom, meter, []).selection, custom)).toBe(
      true,
    )
    expect(meterSide(meter.at, old.at)).toBe(left)
    expect(plan({ row: direct }, { parent: 'part:spare' }).changes.at(-1)?.data.moves).toEqual([
      { partId: 'direct', parentId: 'spare' },
    ])
    const local = reviewPosition(gearSchema, custom, spare, [], left)
    expect(local.selection.bikePosition).toBeUndefined()
    expect(reviewPosition(gearSchema, custom, spare, [], left, right).selection).toEqual({
      slot: left,
      bikePosition: right,
    })
  })
  it('respects omitted meter slots on an arm instead of offering a free mount', () => {
    const set = row('set', crank.typeKey, stored)
    set.identity!.definition.template = {
      key: 'personal.set',
      componentType: crank.typeKey,
      labels: { de: 'Set' },
      slots: [{ key: left, componentType: armType, omits: ['socket'] }],
    }
    const arm = row('arm', armType, mounted)
    arm.identity!.definition.template = {
      key: 'personal.arm',
      componentType: armType,
      labels: { de: 'Arm' },
      slots: [{ key: 'socket', componentType: meter.typeKey }],
    }
    expect(targets(gearSchema, [], [set, arm], meter)).toEqual([set])
    const { selection, slots } = reviewPosition(gearSchema, arm, meter, [set, arm])
    expect(slots).toEqual([])
    expect(hasReviewPosition(gearSchema, meter, selection, arm)).toBe(false)
  })
  it('leaves arm meters and crankset arms to preview, but keeps ordinary children and direct meters independent', () => {
    const child = row('child', 'bike.chainring', { parentId: 'old' })
    const arm = plan(
      { intent: 'swap', row: old, inventory: [...inventory, child] },
      { replacement: 'spare', children: { meter: 'take' } },
    )
    expect(arm.children).toEqual([child])
    expect(arm.changes.at(-1)?.data.moves).toEqual([{ partId: 'old' }, { partId: 'spare', ...mounted }])
    const installed = {
      ...crank,
      at: { ...old.at, gearId: 'bike', parentId: undefined, slot: 'crank_arms', bikePosition: 'crank_arms' },
    }
    const set = plan(
      { intent: 'swap', row: installed, inventory: [installed, old, meter, direct] },
      { identity: { name: 'Set', typeKey: crank.typeKey } },
    )
    expect(set.children).toEqual([direct])
    expect(set.changes.at(-1)?.data.moves).toEqual([
      { partId: 'set' },
      { partId: 'newPart', gearId: 'bike', slot: 'crank_arms', bikePosition: 'crank_arms' },
    ])
  })
  it('round-trips both arms through a shared local slot, with independent choices and explicit sides', () => {
    const holder = row('set', crank.typeKey, stored)
    holder.identity!.definition.template = {
      key: 'personal.set',
      componentType: crank.typeKey,
      labels: { de: 'Set' },
      slots: [{ key: left, componentType: armType, multiple: true }],
    }
    const arms = [old, row('other', armType, { ...mounted, bikePosition: right })]
    const templates = fromInventory(gearSchema, holder, sources(gearSchema, holder, arms), {})
    expect(validate(gearSchema, { templates })).toEqual([])
    const template = templates[0]
    expect(template.slots).toMatchObject([{ key: left, componentType: armType, multiple: true }])
    const input = {
      schema: gearSchema,
      template,
      at,
      language: 'en' as const,
      zone: 'UTC',
      inventory: arms,
      target: holder,
    }
    const kept = planApplication(input, {}).nodes.slice(1)
    expect(kept.map(n => n.occupant)).toEqual(arms)
    const fresh = { ...input, target: undefined, inventory: [] }
    const [a, b] = kept.map(n => n.id)
    const picks = (side?: string) => ({
      '': { name: 'Set' },
      [a]: { mode: 'new' as const, bikePosition: right },
      [b]: { mode: 'new' as const, bikePosition: side },
    })
    expect(planApplication(fresh, picks()).errors).toContain('chooseSide')
    expect(planApplication(fresh, picks(right)).errors).toContain('occupied')
    const result = planApplication(fresh, picks(left))
    expect(result.errors).toEqual([])
    expect(result.changes.find(c => c.kind === 'move')?.data.moves).toMatchObject([
      { parentId: 'templateRoot', slot: left, bikePosition: right },
      { parentId: 'templateRoot', slot: left, bikePosition: left },
    ])
  })
  it('shows a stored replacement only once across pages and retains the actual crankset and side', () => {
    const swap = { parentId: 'set', position: left, removedPartId: 'old', mountedPartId: 'spare' }
    const ops = [old, spare].map(({ target }, index) => ({
      at,
      id: target.id,
      target,
      kind: 'move',
      version: 1,
      sequence: index,
      order: index,
      source: 'manual',
      requestId: 'swap',
      data: { moves: [{ partId: target.id, ...(index ? mounted : {}) }] },
    }))
    const [event] = historyEvents(ops, { exchanges: { old: [swap], spare: [{ ...swap }] } })
    expect(event.exchanges).toEqual([swap])
  })
  it('keeps the nested meter positions of both arms when capturing a shared arm slot', () => {
    const holder = row('set', crank.typeKey, stored)
    holder.identity!.definition.template = {
      key: 'personal.set',
      componentType: crank.typeKey,
      labels: { de: 'Set' },
      slots: [{ key: 'arms', componentType: armType, multiple: true }],
    }
    const arms = [left, right].map(side => row(side, armType, { parentId: 'set', slot: 'arms', bikePosition: side }))
    const meters = [left, right].map(side => row(side + '-meter', meter.typeKey, { parentId: side, position: side }))
    for (const devices of [meters, meters.slice(1)]) {
      const templates = fromInventory(gearSchema, holder, sources(gearSchema, holder, [...arms, ...devices]), {})
      expect(validate(gearSchema, { templates })).toEqual([])
      expect(templates).toHaveLength(2)
      expect(templates[0].slots[0].template).toBe(templates[1].key)
      expect(templates[1].slots.map(s => s.labels?.de)).toEqual(devices.map(d => d.name))
    }
  })

  it('adds a meter to a shared device slot without removing the previous device', () => {
    const slot = { key: 'socket', componentType: meter.typeKey, multiple: true }
    const template = { key: 'personal.arm', componentType: armType, labels: { de: 'Arm' }, slots: [slot] }
    const installed = row('attached', meter.typeKey, { parentId: 'old', slot: 'socket' })
    const loose = row('loose', meter.typeKey, stored)
    const input = {
      schema: gearSchema,
      template,
      at,
      language: 'en' as const,
      zone: 'UTC',
      inventory: [installed, loose],
      target: old,
    }
    const result = planApplication(input, { socket: { mode: 'existing', id: 'loose' } })
    expect(result.errors).toEqual([])
    expect(result.nodes[1].sharing).toEqual([installed])
    expect(result.changes.find(c => c.kind === 'move')?.data.moves).toEqual([
      { parentId: 'old', slot: 'socket', partId: 'loose' },
    ])
  })
})

describe('Handlebar remote positions', () => {
  const { left, right } = remoteSides
  const typeKey = 'bike.handlebar_remote'
  const bikeSlots = [
    ...Object.values(remoteSides).map(key => ({ key, componentType: typeKey, multiple: true })),
    ...Object.values(shifterSides).map(key => ({ key, componentType: 'bike.shift_lever' })),
  ]
  const bike = { ...row('bike', 'bike', { state: 'active' }), bikeSlots }
  const bar = { ...row('bar', 'bike.handlebar', { state: 'stored', free: true }, false), bikeSlots }
  const mounted = { gearId: 'bike', slot: left, bikePosition: left }
  const first = row('first', typeKey, mounted)
  const second = row('second', typeKey, mounted)
  const shifter = row('shift', 'bike.trigger', {
    gearId: 'bike',
    slot: shifterSides.left,
    bikePosition: shifterSides.left,
  })
  const incoming = row('spare', typeKey, { state: 'stored', free: true })
  const base: EditorInput = {
    at: '2026-03-01T10:00:00Z',
    inventory: [bar, first, second, shifter, incoming],
    equipment: [bike],
    row: incoming,
    intent: 'transfer',
    gearId: 'bike',
  }
  function place(input: EditorInput, choice: Partial<ReturnType<typeof initialDraft>>) {
    return planPart(gearSchema, input, { ...initialDraft(gearSchema, input), ...choice })
  }

  it('shares each side without occupying a shifter position or guessing a side', () => {
    expect(place(base, {}).problem).toBe('slot')
    expect(place(base, { slot: shifterSides.left }).problem).toBe('slot')
    const plan = place(base, { slot: left })
    expect(plan.problem).toBeUndefined()
    expect(plan.positions.map(p => [p.slot.key, p.occupant])).toEqual([
      [left, undefined],
      [right, undefined],
    ])
    expect(plan.changes.at(-1)?.data.moves).toMatchObject([{ partId: 'spare', ...mounted }])
    const shift = place(
      { ...base, row: undefined, intent: 'create' },
      { identity: { typeKey: 'bike.trigger', name: 'New' } },
    )
    expect(shift.positions.map(p => p.occupant)).toEqual([shifter, undefined])
  })

  it('distinguishes a conflicting free name from a documented shared position', () => {
    const old = row('old', 'bike.brake_lever', { gearId: 'bike', slot: left })
    const plan = place({ ...base, inventory: [...base.inventory, old] }, { slot: left })
    expect(plan.positions[0].occupant).toBe(old)
    expect(plan.changes.at(-1)?.data.moves).toMatchObject([{ partId: 'spare', ...mounted }])
  })

  it('swaps just the selected device and keeps its side', () => {
    const plan = place({ ...base, row: second, intent: 'swap' }, { replacement: 'spare' })
    expect(plan.problem).toBeUndefined()
    expect(plan.changes.at(-1)?.data.moves).toMatchObject([{ partId: 'second' }, { partId: 'spare', ...mounted }])
  })

  it('adds another device to a stored bar and defers every device on a replaced bar to preview', () => {
    const children = ['one', 'two'].map(id => row(id, typeKey, { parentId: 'bar', slot: left, bikePosition: left }))
    const inventory = [...base.inventory, ...children]
    const plan = place({ ...base, inventory }, { parent: 'part:bar', slot: left })
    expect(plan.problem).toBeUndefined()
    expect(plan.changes.at(-1)?.data.moves).toMatchObject([
      { partId: 'spare', parentId: 'bar', slot: left, bikePosition: left },
    ])
    const old = { ...bar, at: { ...bar.at, free: false, state: 'mounted' as const, gearId: 'bike', slot: 'handlebar' } }
    const swap = place(
      { ...base, intent: 'swap', row: old, inventory: [old, ...children, first, second] },
      {
        identity: { typeKey: bar.typeKey, name: 'Replacement bar' },
      },
    )
    expect(swap.problem).toBeUndefined()
    expect(swap.children).toEqual([])
    expect(swap.changes.at(-1)?.data.moves).toMatchObject([
      { partId: 'bar' },
      { partId: 'newPart', gearId: 'bike', slot: 'handlebar' },
    ])
  })

  it.each([false, true])('honors local capacity (multiple %s), independent of the slot name and side', multiple => {
    const holder = row('custom', 'bike.handlebar', { state: 'stored', free: true })
    holder.identity!.definition.template = {
      key: 'personal.bar',
      labels: { de: 'Lenker' },
      componentType: holder.typeKey,
      slots: [{ key: left, componentType: typeKey, multiple }],
    }
    const block = row('mounted', typeKey, { parentId: 'custom', slot: left, bikePosition: right })
    const wheel = row('wrong', 'bike.wheel', { free: true })
    wheel.identity!.definition.template = { ...holder.identity!.definition.template, componentType: wheel.typeKey }
    const input = { ...base, initialParent: 'part:custom', inventory: [holder, block, incoming, wheel] }
    expect(place(input, { slot: left }).problem).toBe('slot')
    expect(place(input, { bikePosition: shifterSides.left }).problem).toBe('slot')
    const plan = place(input, { bikePosition: right })
    expect(plan.parents).toEqual([bike, holder])
    expect(plan.positions[0].occupant).toBe(multiple ? undefined : block)
    expect(plan.changes.at(-1)?.data.moves).toMatchObject([
      { partId: 'spare', parentId: 'custom', slot: left, bikePosition: right },
    ])
  })
})
