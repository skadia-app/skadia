import { describe, expect, it } from 'vitest'
import type { PersonalCatalog } from '@/lib/gearSchema'
import { gearSchema } from '@/lib/generatedGearSchema'
import { dropLostDefaults } from './prune'

const field = { key: 'personal.f', labelDe: 'F', valueType: 'string' }
const before: PersonalCatalog = {
  attributes: [field],
  componentTypes: [{ key: 'personal.sub', labelDe: 'Sub', parentKey: 'bike.chain' }],
  componentOverrides: {
    'bike.chain': { attributeKeys: ['personal.f'] },
    'personal.sub': { attributeDefaults: { 'personal.f': 'a' } },
  },
  templates: [
    {
      key: 'personal.t',
      labels: { de: 'T' },
      gearType: 'bike',
      slots: [{ key: 'chain', componentType: 'bike.chain', attributeDefaults: { 'personal.f': 'b', other: 1 } }],
    },
  ],
}

describe('defaults of a field that goes away', () => {
  it('drops them on the type, its subtypes and template positions, but leaves others alone', () => {
    const { draft, dropped } = dropLostDefaults(gearSchema, before, {
      ...before,
      componentOverrides: { ...before.componentOverrides, 'bike.chain': { attributeKeys: [] } },
    })
    expect(dropped).toEqual(['personal.f'])
    expect(draft.componentOverrides?.['personal.sub'].attributeDefaults).toEqual({})
    expect(draft.templates?.[0].slots[0].attributeDefaults).toEqual({ other: 1 })
  })

  it('drops them when the type no longer inherits the field or the field changes its kind', () => {
    const moved = { ...before, componentTypes: [{ key: 'personal.sub', labelDe: 'Sub' }] }
    expect(
      dropLostDefaults(gearSchema, before, moved).draft.componentOverrides?.['personal.sub'].attributeDefaults,
    ).toEqual({})
    const number = { ...before, attributes: [{ ...field, valueType: 'number' }] }
    expect(dropLostDefaults(gearSchema, before, number).dropped).toEqual(['personal.f'])
    const renamed = { ...before, attributes: [{ ...field, labelDe: 'G' }] }
    expect(dropLostDefaults(gearSchema, before, renamed).draft).toBe(renamed)
  })
})
