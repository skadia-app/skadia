import { describe, expect, it } from 'vitest'
import type { WorkshopRow } from '@/api/workshop'
import { gearSchema } from '@/lib/generatedGearSchema'
import { capturedLayout, sources, fromInventory, hasConflictingDefaults, promote, type Choices } from './capture'
import type { Template } from './model'
import { validate } from './validate'

function item(id: string, typeKey: string, gearId?: string, parentId?: string): WorkshopRow {
  const target = { kind: gearId ? 'part' : 'gear', id }
  const at = { gearId, parentId, free: false, active: true, reminders: true, state: 'mounted' as const }
  return {
    target,
    name: typeKey,
    typeKey,
    at,
    today: at,
    totals: {},
    lifetime: {},
    review: 'none',
    identity: {
      name: typeKey,
      typeKey,
      serialNumber: 'fixture serial',
      purchasedAt: '2026-03-19',
      definition: { target, typeKey },
    },
  }
}
describe('Saving inventory definitions', () => {
  it('copies just the selected technical fields and rules across nested templates, without instance data', () => {
    const bike = item('bike', 'bike')
    const wheel = item('wheel', 'bike.wheel', 'bike')
    const spoke = item('spokes', 'bike.spoke', 'bike', 'wheel')
    spoke.attributes = { quantity: 32, serial_number: 'fixture serial' }
    spoke.identity!.definition.defaults = {
      measurements: [
        { key: 'depth', labels: { de: 'Tiefe' }, unitGroup: 'length', unit: 'mm', direction: 'decreasing' },
      ],
      tasks: [{ key: 'inspect', labels: { de: 'Prüfen' }, conditions: [{ metric: 'elapsed_days', limit: 7 }] }],
    }
    const items = sources(gearSchema, bike, [spoke, wheel, item('other', 'bike.tire', 'another')])
    expect(items.map(i => i.row.target.id)).toEqual(['wheel', 'spokes'])
    const blank = fromInventory(gearSchema, bike, items, {})
    const spokes = (template: Template) => template.slots.find(slot => slot.key === 'spoke')
    expect(spokes(blank[1])).toMatchObject({ attributeDefaults: {}, measurements: [], tasks: [] })
    const templates = fromInventory(gearSchema, bike, items, {
      'part:spokes': { fields: ['quantity', 'serial_number'], tasks: ['inspect'] },
    })
    expect(templates[0].slots.find(slot => slot.labels?.de === 'bike.wheel')?.template).toBe(templates[1].key)
    expect(spokes(templates[1])?.attributeDefaults).toEqual({ quantity: 32 })
    expect(spokes(templates[1])?.tasks).toEqual(spoke.identity!.definition.defaults.tasks)
    expect(JSON.stringify(templates)).not.toMatch(/fixture serial|purchasedAt|depth|another/)
    expect(validate(gearSchema, { templates })).toEqual([])
  })
  const at = (row: WorkshopRow, place: Partial<WorkshopRow['at']>) => ({ ...row, today: { ...row.today, ...place } })
  const slots = (template: Template) => new Map(template.slots.map(slot => [slot.key, slot]))
  it('keeps sides, free positions, alternatives and the layout of assemblies without own parts', () => {
    const bike = item('bike', 'bike')
    const front = at(item('front', 'bike.wheel', 'bike'), { slot: 'wheel_front' })
    const rear = at(item('rear', 'bike.wheel', 'bike'), { slot: 'wheel_rear' })
    const tire = at(item('tire', 'bike.tire', 'bike', 'front'), { slot: 'tire' })
    const templates = fromInventory(gearSchema, bike, sources(gearSchema, bike, [front, rear, tire]), {})
    const [top, wheel] = templates.map(slots)
    expect(templates).toHaveLength(2)
    expect(top.get('wheel_front')?.labels?.en).toBe('Front wheel')
    // The wheel without own parts keeps the shared layout; the other one has its own without the omitted cassette.
    expect(top.get('wheel_rear')?.template).toBe('bike.wheel')
    expect(wheel.has('cassette')).toBe(false)
    expect(wheel.get('tube')?.alternative).toBe(wheel.get('sealant')?.alternative)
    // The tire on the wheel fills the front position; the rear one stays free on the bike.
    expect(top.has('tire_front')).toBe(false)
    expect(top.has('tire_rear')).toBe(true)
    expect(top.get('chain')?.alternative).toBe(top.get('belt')?.alternative)
    expect(validate(gearSchema, { templates })).toEqual([])
  })
  it('takes only parts mounted now, under the position recorded for them', () => {
    const bike = item('bike', 'bike')
    const parts = [
      at(item('old', 'bike.saddle', 'bike'), { gearId: undefined, free: true, state: 'stored' }),
      at(item('gone', 'bike.chain', 'bike'), { state: 'retired', slot: 'chain' }),
      at(item('left', 'bike.brake_hose', 'bike'), { position: 'Left lever' }),
      { ...at(item('a', 'bike.tire', 'bike'), {}), name: 'Tire A' },
      { ...at(item('b', 'bike.tire', 'bike'), {}), name: 'Tire B' },
      item('bar', 'bike.handlebar', 'bike'),
    ]
    const found = sources(gearSchema, bike, parts)
    expect(found.map(entry => entry.row.target.id)).toEqual(['left', 'a', 'b', 'bar'])
    const layout = capturedLayout(gearSchema, bike, found)[0].positions
    const taken = layout.filter(position => position.rows.length)
    expect(taken.map(({ slot, rows }) => [slot.labels?.de ?? slot.key, rows[0].target.id])).toEqual([
      // The only possible position needs no recorded side; equal parts without one keep their names.
      ['handlebar', 'bar'],
      ['Left lever', 'left'],
      ['Tire A', 'a'],
      ['Tire B', 'b'],
    ])
    expect(layout.some(({ slot }) => slot.key === 'saddle')).toBe(true)
    expect(layout.some(({ slot }) => slot.key === 'tire_front')).toBe(false)
  })
  it('promotes a numeric field with its unit under a new stable key without replacing other type defaults', () => {
    const spoke = item('spokes', 'bike.spoke', 'bike')
    const own = { componentOverrides: { 'bike.spoke': { attributeDefaults: { quantity: 32 } } } }
    const { draft, key } = promote(own, spoke, {
      key: 'width',
      label: 'Width',
      unitGroup: 'length',
      unit: 'mm',
      value: 1.75,
    })
    expect(draft.attributes?.[0]).toMatchObject({ key, valueType: 'unit_number' })
    expect(draft.componentOverrides?.['bike.spoke'].attributeDefaults).toEqual({
      quantity: 32,
      [key]: { unit: 'mm', value: 1.75 },
    })
    expect(validate(gearSchema, draft)).toEqual([])
    expect(own.componentOverrides['bike.spoke'].attributeDefaults).toEqual({ quantity: 32 })
  })
})

it('captures each device on a shared remote side with its own defaults and the actual capacity', () => {
  const bike = item('bike', 'bike')
  const key = 'handlebar_remote_left'
  const componentType = 'bike.handlebar_remote'
  bike.bikeSlots = [{ key, componentType, multiple: true, labels: { de: 'Fernbedienung links' } }]
  const devices = ['one', 'two'].map(name => ({
    ...item(name, componentType, 'bike'),
    name,
    attributes: { 'bike.remote_functions': [name === 'one' ? 'fork' : 'seatpost'] },
  }))
  const entries = sources(
    gearSchema,
    bike,
    devices.map(row => ({ ...row, today: { ...row.today, slot: key, bikePosition: key, position: key } })),
  )
  const templates = fromInventory(gearSchema, bike, entries, {
    'part:one': { fields: ['bike.remote_functions'] },
    'part:two': { fields: ['bike.remote_functions'] },
  })
  const slots = templates[0].slots.filter(slot => slot.componentType === componentType)
  expect(slots.map(slot => [slot.labels?.de, slot.multiple, slot.attributeDefaults])).toEqual([
    ['one', true, { 'bike.remote_functions': ['fork'] }],
    ['two', true, { 'bike.remote_functions': ['seatpost'] }],
  ])
  expect(validate(gearSchema, { templates })).toEqual([])
})

describe('Defaults on one shared personal position', () => {
  function capture(values = [['fork'], ['seatpost']]) {
    const bike = item('bike', 'bike')
    const layout: Template = {
      key: 'personal.controls',
      labels: { de: 'Bedienelemente', en: 'Controls' },
      gearType: 'bike',
      groups: { controls: { de: 'Lenker', en: 'Handlebar' } },
      slots: [
        {
          key: 'personal.clamp',
          labels: { de: 'Schelle', en: 'Clamp' },
          componentType: 'bike.handlebar_remote',
          multiple: true,
          group: 'controls',
          alternative: 'controls',
          requiresClosed: ['personal.other'],
          measurements: [
            {
              key: 'reach',
              labels: { de: 'Abstand', en: 'Reach' },
              unitGroup: 'length',
              unit: 'mm',
              direction: 'increasing',
            },
          ],
        },
        { key: 'personal.other', componentType: 'bike.handlebar_remote', alternative: 'controls' },
      ],
    }
    bike.identity!.definition.template = layout
    const parts = values.map((value, index) => {
      const row = item(String(index), 'bike.handlebar_remote', 'bike')
      return { ...row, today: { ...row.today, slot: 'personal.clamp' }, attributes: { 'bike.remote_functions': value } }
    })
    const items = sources(gearSchema, bike, parts)
    const holders = capturedLayout(gearSchema, bike, items)
    return { bike, layout, items, holders }
  }
  const fields = { fields: ['bike.remote_functions'] }
  it.each<Choices>([{ 'part:0': fields, 'part:1': fields }, { 'part:0': fields }, { 'part:1': fields }])(
    'rejects differing selected defaults instead of keeping only the first part',
    choices => {
      const { bike, items, holders } = capture()
      expect(hasConflictingDefaults(gearSchema, holders, items, choices)).toBe(true)
      expect(() => fromInventory(gearSchema, bike, items, choices)).toThrow(
        'Shared positions require matching template defaults',
      )
    },
  )
  it.each([false, true])('preserves one physical slot and its rules with matching defaults selected=%s', selected => {
    const { bike, layout, items, holders } = capture(selected ? [['fork'], ['fork']] : undefined)
    const choices: Choices = selected ? { 'part:0': fields, 'part:1': fields } : {}
    const original = structuredClone({ bike, items, choices })
    const run = () => fromInventory(gearSchema, bike, items, choices)[0]
    expect(hasConflictingDefaults(gearSchema, holders, items, choices)).toBe(false)
    const first = run()
    expect(first.slots).toEqual([
      {
        ...layout.slots[0],
        template: undefined,
        attributeDefaults: selected ? { 'bike.remote_functions': ['fork'] } : {},
        tasks: [],
      },
      layout.slots[1],
    ])
    expect(first.groups).toEqual(layout.groups)
    expect(run()).toEqual({ ...first, key: expect.any(String) })
    expect({ bike, items, choices }).toEqual(original)
  })
  it('treats multi-choice values as sets without reordering installed values', () => {
    const { bike, items, holders } = capture([
      ['seatpost', 'fork'],
      ['fork', 'seatpost'],
    ])
    const choices = { 'part:0': fields, 'part:1': fields }
    expect(hasConflictingDefaults(gearSchema, holders, items, choices)).toBe(false)
    expect(fromInventory(gearSchema, bike, items, choices)[0].slots[0].attributeDefaults).toEqual({
      'bike.remote_functions': ['seatpost', 'fork'],
    })
    expect(items[0].row.attributes).toEqual({ 'bike.remote_functions': ['seatpost', 'fork'] })
  })
  it('compares selected rule definitions, not only their keys', () => {
    const { bike, items, holders } = capture()
    for (const [index, source] of items.entries())
      source.defaults = {
        ...source.defaults,
        tasks: [
          {
            key: 'inspect',
            labels: { de: 'Prüfen', en: 'Inspect' },
            conditions: [{ metric: 'elapsed_days', limit: index + 7 }],
          },
        ],
      }
    const choices = { 'part:0': { tasks: ['inspect'] }, 'part:1': { tasks: ['inspect'] } }
    expect(hasConflictingDefaults(gearSchema, holders, items, choices)).toBe(true)
    expect(() => fromInventory(gearSchema, bike, items, choices)).toThrow(
      'Shared positions require matching template defaults',
    )
    expect(
      hasConflictingDefaults(gearSchema, holders, items, { 'part:0': { tasks: [] }, 'part:1': { tasks: [] } }),
    ).toBe(false)
  })
})
