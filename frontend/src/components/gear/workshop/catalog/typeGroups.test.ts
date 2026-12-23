import { describe, expect, it } from 'vitest'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import type { ComponentType } from '@/lib/generatedGearSchema'
import { partTypeGroups } from './typeGroups'

const type = (key: string, name: string, extra: Partial<ComponentType> = {}): ComponentType => ({
  key,
  labelDe: name,
  labels: { de: name },
  ...extra,
})
const bike = { scopes: ['bike'] }
const types = [
  type('x.tyre', 'Tyre', { group: 'wheels', workshop: bike }),
  type('x.tubeless', 'Tubeless tyre', { parentKey: 'x.tyre' }),
  type('x.frame', 'Frame', { group: 'chassis', workshop: bike }),
  type('x.insole', 'Insole', { group: 'general', workshop: { scopes: ['shoes'] } }),
  type('personal.lamp', 'Lamp'),
]
// An own template lists the tyre under a group of its own.
const schema = {
  gearTypes: [{ key: 'x.vehicle' }],
  componentTypes: types,
  templates: [
    {
      key: 'personal.vehicle',
      labels: { de: 'Vehicle' },
      gearType: 'x.vehicle',
      groups: { mine: { de: 'Mine' } },
      slots: [
        { key: 'front', componentType: 'x.tyre', group: 'mine' },
        { key: 'lamp', componentType: 'personal.lamp', group: 'mine' },
      ],
    },
  ],
} as unknown as EffectiveGearSchema

describe('Part type groups', () => {
  it('keeps the catalog group of a type whatever an own template says and nests subtypes below their parent', () => {
    const groups = partTypeGroups(schema, types, 'en')
    expect(groups.map(group => group.key)).toEqual(['bike:chassis', 'bike:wheels', 'shoes:general', ''])
    expect(groups[1].entries.map(entry => [entry.type.key, entry.depth])).toEqual([
      ['x.tyre', 0],
      ['x.tubeless', 1],
    ])
    expect(groups[3].entries.map(entry => entry.type.key)).toEqual(['personal.lamp'])
  })

  it('keeps a matching subtype in its parent group when the parent is filtered out', () => {
    const groups = partTypeGroups(schema, [types[1]], 'en')
    expect(groups).toMatchObject([{ key: 'bike:wheels', entries: [{ type: types[1], depth: 0 }] }])
  })
})
