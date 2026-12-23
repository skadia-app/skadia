import { describe, expect, it } from 'vitest'
import type { WorkshopRow } from '@/api/workshop'
import { gearSchema } from '@/lib/generatedGearSchema'
import { capturedLayout, sources, fromInventory, promote } from './capture'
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
