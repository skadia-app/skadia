import { expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { gearSchema } from '@/lib/generatedGearSchema'
import type { WorkshopInterval, WorkshopRow } from '@/api/workshop'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import { intervalGroups } from './historyGroups'
import { positionLabels } from '../positionLabels'

const schema = {
  gearTypes: [{ key: 'synthetic.vehicle' }],
  componentTypes: [
    { key: 'synthetic.tyre', group: 'wheels', labels: { de: 'Reifen', en: 'Tyre' } },
    { key: 'synthetic.lamp', labels: { de: 'Lampe', en: 'Lamp' } },
  ],
  templates: [
    {
      gearType: 'synthetic.vehicle',
      slots: [
        { key: 'front', componentType: 'synthetic.tyre', group: 'mine' },
        { key: 'roof', componentType: 'synthetic.lamp', group: 'mine' },
      ],
      groups: { mine: { de: 'Eigene', en: 'Mine' } },
    },
  ],
} as unknown as EffectiveGearSchema

const row = (kind: string, id: string, typeKey: string) =>
  ({ target: { kind, id }, name: id, typeKey }) as unknown as WorkshopRow
const rows = [
  row('gear', 'vehicle', 'synthetic.vehicle'),
  row('part', 'tyre', 'synthetic.tyre'),
  row('part', 'lamp', 'synthetic.lamp'),
]
const mounted = (partId: string, position: string, gearId = 'vehicle') =>
  ({ partId, position, gearId }) as WorkshopInterval

it('groups an interval like the parts list, by the catalog group before the group of its slot', () => {
  const groupOf = intervalGroups(rows, schema, 'en', i18n.getFixedT('en'))
  expect(groupOf(mounted('tyre', 'front'))).toEqual({ key: 'other:wheels', label: 'Wheels' })
  expect(groupOf(mounted('lamp', 'roof'))).toEqual({ key: 'layout:mine', label: 'Mine' })
  expect(groupOf(mounted('unknown', 'roof', 'elsewhere'))).toEqual({ key: 'other', label: 'Other parts' })
})

it('names the sport of a group once parts of several sports share its name', () => {
  const workshop = (scope: string) => ({ workshop: { scopes: [scope] } })
  const mixed = {
    gearTypes: [],
    templates: [],
    componentTypes: [
      { key: 'synthetic.bag', group: 'equipment', labels: { de: 'Tasche' }, ...workshop('bike') },
      { key: 'synthetic.lace', group: 'equipment', labels: { de: 'Senkel' }, ...workshop('shoes') },
    ],
  } as unknown as EffectiveGearSchema
  const groupOf = intervalGroups(
    [row('part', 'bag', 'synthetic.bag'), row('part', 'lace', 'synthetic.lace')],
    mixed,
    'en',
    i18n.getFixedT('en'),
  )
  const labels = [groupOf(mounted('bag', '')).label, groupOf(mounted('lace', '')).label]
  expect(new Set(labels).size).toBe(2)
  expect(labels[0]).toMatch(/bike/i)
})

it('labels slot keys from the equipment templates and falls back to the part type', () => {
  const label = positionLabels(rows, schema, 'en')
  expect(label('front')).toBe('Tyre')
  expect(label('roof')).toBe('Lamp')
  // A typed name stays as it is.
  expect(label('missing')).toBe('missing')
})

it('names a position within an assembly by the assembly it belongs to', () => {
  const label = positionLabels([], gearSchema, 'de')
  expect(label('spoke_front')).toBe('Speichen vorne')
  expect(label('sealant_front')).toBe('Dichtmilch vorne')
})
