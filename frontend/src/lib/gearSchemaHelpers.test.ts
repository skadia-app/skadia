import { describe, expect, it } from 'vitest'

import { gearSchema } from './generatedGearSchema'
import {
  assignmentRoleLabel,
  componentTypeAttributes,
  gearSchemaLabel,
  gearSchemaLabelCandidates,
  gearTypeDefaultsToPrimary,
  gearTypePathLabel,
  offered,
  typeAncestry,
  typesByKey,
  holdsParts,
  validUnitNumber,
} from './gearSchemaHelpers'

describe('technical numbers', () => {
  it('accepts only finite numeric values with an offered unit', () => {
    const field = { allowedUnits: ['mm', 'cm'] }
    expect(validUnitNumber(field, { value: 0, unit: 'mm' })).toBe(true)
    expect(validUnitNumber(field, { value: 12.5, unit: 'cm' })).toBe(true)
    for (const value of [
      null,
      undefined,
      12,
      { value: '12', unit: 'mm' },
      { value: Number.NaN, unit: 'mm' },
      { value: Number.POSITIVE_INFINITY, unit: 'mm' },
      { value: 12, unit: 'kg' },
      { value: 12, unit: 1 },
      { value: 12 },
      { unit: 'mm' },
    ]) {
      expect(validUnitNumber(field, value)).toBe(false)
    }
    expect(validUnitNumber({}, { value: 12, unit: 'mm' })).toBe(false)
  })
})

describe('gearSchemaLabel', () => {
  it('uses localized labels before falling back to labelDe', () => {
    expect(
      gearSchemaLabel(
        {
          labelDe: 'Rahmenmaterial',
          labels: { de: 'Rahmenmaterial', en: 'Frame material' },
        },
        'en',
      ),
    ).toBe('Frame material')
  })

  it('falls back to labelDe only when labels are absent', () => {
    expect(
      gearSchemaLabel(
        {
          labelDe: 'Rahmenmaterial',
        },
        'en',
      ),
    ).toBe('Rahmenmaterial')
  })

  it('returns unique labels across all supported languages for schema comparisons', () => {
    expect(
      gearSchemaLabelCandidates({
        labelDe: 'Rahmenmaterial',
        labels: {
          de: 'Rahmenmaterial',
          en: 'Frame material',
          fr: 'Matériau du cadre',
          it: 'Materiale telaio',
          es: 'Material del cuadro',
        },
      }),
    ).toEqual(['Rahmenmaterial', 'Frame material', 'Matériau du cadre', 'Materiale telaio', 'Material del cuadro'])
  })
})

describe('assignmentRoleLabel', () => {
  it('localizes assignment roles from the schema', () => {
    expect(assignmentRoleLabel(gearSchema, 'additional', 'en')).toBe('Additional')
    expect(assignmentRoleLabel(gearSchema, 'worn', 'fr')).toBe('Porté')
    expect(assignmentRoleLabel(gearSchema, 'primary', 'de')).toBe('Hauptausrüstung')
  })

  it('returns undefined for an unknown role', () => {
    expect(assignmentRoleLabel(gearSchema, 'not-a-role', 'en')).toBeUndefined()
  })
})

describe('gearTypeDefaultsToPrimary', () => {
  it('is true for bikes and false for worn gear or unknown types', () => {
    expect(gearTypeDefaultsToPrimary(gearSchema, 'bike.road')).toBe(true)
    expect(gearTypeDefaultsToPrimary(gearSchema, 'helmet')).toBe(false)
    expect(gearTypeDefaultsToPrimary(gearSchema, 'not-a-type')).toBe(false)
  })
})

describe('hidden catalog entries', () => {
  const position = (values?: Record<string, unknown> | 'all') =>
    componentTypeAttributes(gearSchema, 'bike.front_tire', values)
      .map(field => field.key)
      .filter(key => key.startsWith('position'))

  it('offers one position field per side and keeps a stored value of the other one', () => {
    expect(position()).toEqual(['position.front_rear'])
    expect(position({ position: 'front' })).toEqual(['position.front_rear', 'position'])
    expect(position('all')).toEqual(['position.front_rear', 'position'])
  })

  it('offers only checked bike and wheel templates besides the own and the chosen one', () => {
    const own = { key: 'personal.shoes', labels: { de: 'Meine Schuhe' }, gearType: 'shoes', slots: [] }
    const templates = [...(gearSchema.templates ?? []), own]
    expect(offered(templates).map(template => template.key)).toEqual(['bike', 'bike.wheel', 'personal.shoes'])
    expect(offered(templates, 'ski').map(template => template.key)).toContain('ski')
  })

  it('offers a field again that a subtype lists itself', () => {
    const schema = {
      ...gearSchema,
      componentTypes: [
        ...(gearSchema.componentTypes ?? []),
        { key: 'personal.tire', labelDe: 'Eigener', parentKey: 'bike.front_tire', attributeKeys: ['position'] },
      ],
    }
    expect(componentTypeAttributes(schema, 'personal.tire').map(field => field.key)).toContain('position')
  })
})

describe('gearTypePathLabel', () => {
  it('names a type like the one above it only once', () => {
    expect(gearTypePathLabel(gearSchema, 'bike.gravel.gravelbike', 'de')).toBe('Fahrrad / Gravelbike')
    expect(gearTypePathLabel(gearSchema, 'bike.gravel.cyclocross', 'de')).toBe('Fahrrad / Gravelbike / Cyclocross')
  })
})

describe('typeAncestry', () => {
  const keys = (types: { key: string; parentKey?: string }[], key: string) =>
    typeAncestry(typesByKey(types), key).map(type => type.key)

  it('lists a type with the types above it, and ends at a gap or a circle', () => {
    expect(keys([{ key: 'a', parentKey: 'b' }, { key: 'b', parentKey: 'c' }, { key: 'c' }], 'a')).toEqual([
      'a',
      'b',
      'c',
    ])
    expect(keys([{ key: 'a', parentKey: 'gone' }], 'a')).toEqual(['a'])
    expect(
      keys(
        [
          { key: 'a', parentKey: 'b' },
          { key: 'b', parentKey: 'a' },
        ],
        'a',
      ),
    ).toEqual(['a', 'b'])
    expect(keys([{ key: 'a' }], 'unknown')).toEqual([])
  })
})

it('gives parts to equipment, not to supplies or sensors', () => {
  expect(['primary', 'accessory', 'consumable', 'sensor', undefined].map(holdsParts)).toEqual([
    true,
    true,
    false,
    false,
    true,
  ])
})
