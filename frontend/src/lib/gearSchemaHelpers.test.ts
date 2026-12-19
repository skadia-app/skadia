import { describe, expect, it } from 'vitest'

import { gearSchema } from './generatedGearSchema'
import { assignmentRoleLabel, gearSchemaLabel, gearSchemaLabelCandidates } from './gearSchemaHelpers'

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
