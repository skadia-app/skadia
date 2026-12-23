import { describe, expect, it } from 'vitest'

import { gearSchema } from './generatedGearSchema'
import {
  assignmentRoleLabel,
  gearSchemaLabel,
  gearSchemaLabelCandidates,
  gearTypeDefaultsToPrimary,
  gearTypePathLabel,
  typeAncestry,
  typesByKey,
} from './gearSchemaHelpers'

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
