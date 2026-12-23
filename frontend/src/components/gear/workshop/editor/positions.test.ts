import { describe, expect, it } from 'vitest'
import type { WorkshopLocation, WorkshopRow } from '@/api/workshop'
import { gearSchema, type WorkshopTemplate } from '@/lib/generatedGearSchema'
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
