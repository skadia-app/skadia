import { expect, it } from 'vitest'
import { gearSchema } from '@/lib/generatedGearSchema'
import { mountedPartGroup, partGroup, partUsage } from './partGroups'

const types = new Map(gearSchema.componentTypes!.map(type => [type.key, type]))

it('gives every part type of the catalog a labelled group', () => {
  const missing = [...types.keys()].filter(key => !partGroup(types, key)?.group)
  expect(missing).toEqual([])
})

it('uses the layout of an equipment only for types the catalog leaves open', () => {
  const own = new Map([...types, ['personal.wing', { key: 'personal.wing', labelDe: 'Wing' }]])
  const layout = {
    groups: { mine: { de: 'Mine' }, drive: { de: 'Antrieb' } },
    slots: [
      { key: 'chain', componentType: 'bike.chain', group: 'mine' },
      { key: 'ring', componentType: 'bike.chainring', group: 'drive' },
      { key: 'wing', componentType: 'personal.wing', group: 'mine' },
      { key: 'gear', componentType: 'personal.wing', group: 'drive' },
    ],
  }
  expect(mountedPartGroup(own, 'bike.chain', layout, 'chain').key).toBe('bike:drive')
  // Without a position the part stays in the same group.
  expect(mountedPartGroup(own, 'bike.chain', layout).key).toBe('bike:drive')
  expect(mountedPartGroup(own, 'personal.wing', layout, 'wing')).toEqual({ key: 'layout:mine', labels: { de: 'Mine' } })
  expect(mountedPartGroup(own, 'personal.wing', layout, 'gear').key).toBe('bike:drive')
  expect(mountedPartGroup(own, 'personal.wing', layout).key).toBe('other')
})

it('tells wear parts from consumables, also for subtypes', () => {
  expect(partUsage(types, 'bike.front_tire')).toBe('wear')
  expect(partUsage(types, 'bike.tubeless_sealant')).toBe('consumable')
  expect(partUsage(types, 'bike.frame')).toBeUndefined()
})
