import { describe, expect, it } from 'vitest'
import type { WorkshopLocation, WorkshopRow } from '@/api/workshop'
import { gearSchema } from '@/lib/generatedGearSchema'
import { targets, withType } from './catalog'
import { suggestedSlot } from './placement'
import { occupancy } from './positions'
import { initialDraft, planPart, type EditorInput } from './plan'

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

describe('Inventory and technical snapshots', () => {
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

  it('names parts with number and place so that equal names stay apart', async () => {
    const { placedTitle } = await import('./fields')
    const rows = [bike, otherBike, wheel, { ...spareChain, number: 7 }]
    expect(placedTitle({ ...spareChain, number: 7 }, rows, 'In stock')).toBe('spare-chain #7 · In stock')
    expect(placedTitle(tire, rows, 'In stock')).toBe('tire · wheel')
    expect(placedTitle(otherChain, rows, 'In stock')).toBe('other-chain · other-bike')
    expect(placedTitle(bike, rows, 'In stock')).toBe('bike')
  })
})
