import { describe, expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { gearSchema } from '@/lib/generatedGearSchema'
import { mergeDraft } from '../catalog/model'
import { partTypeOptions, withType } from './catalog'
import { fieldFormat, fieldOptions, gearTypeOptions } from './options'

const t = i18n.getFixedT('en')

describe('catalog choices', () => {
  const schema = mergeDraft(gearSchema, {
    attributes: [
      { key: 'personal.a', labelDe: 'Coating', labels: { de: 'Coating' }, valueType: 'string' },
      { key: 'personal.b', labelDe: 'Coating', labels: { de: 'Coating' }, valueType: 'number' },
      { key: 'personal.c', labelDe: 'Loose', labels: { de: 'Loose' }, valueType: 'string' },
    ],
    componentOverrides: {
      'bike.chain': { attributeKeys: ['personal.a'] },
      'bike.saddle': { attributeKeys: ['personal.b'] },
    },
  })

  it('tells fields of the same name apart by area, kind and type', () => {
    const options = fieldOptions(schema, schema.personal!.attributes!, 'en', t)
    expect(options.map(option => [option.displayLabel, option.heading, option.detail])).toEqual([
      ['Coating', 'Bikes · Drivetrain', 'Text · Chain'],
      ['Coating', 'Bikes · Seat', 'Number · Saddle'],
      ['Loose', 'Not used by any type yet', 'Text'],
    ])
  })

  it('names the type above also when both have the same name', () => {
    const [above, below] = ['bike.gravel', 'bike.gravel.gravelbike'].map(key =>
      gearTypeOptions(schema, 'en').find(type => type.key === key),
    )
    expect(below?.displayLabel).toBe(above?.displayLabel)
    expect([above?.detail, below?.detail]).toEqual(['Bike', 'Bike / Gravel bike'])
  })

  it('shows the types above a part or equipment type and keeps the synonyms', () => {
    const parts = partTypeOptions(schema, 'en', t)
    expect(parts.find(type => type.key === 'bike.air_shock')).toMatchObject({ detail: 'Shock' })
    expect(parts.find(type => type.key === 'bike.cassette')?.displayLabel).toContain('Rear sprockets')
    const child = gearTypeOptions(schema, 'en').find(type => type.detail)
    expect(child).toMatchObject({ heading: expect.any(String), parentKey: expect.any(String) })
  })

  it('names every kind of field', () => {
    for (const field of gearSchema.attributes)
      expect(fieldFormat(schema, field, 'en', t), field.key).not.toContain('workshop.')
  })

  it('starts a part with the shared template although the account has its own', () => {
    const wheel = gearSchema.templates!.find(template => template.key === 'bike.wheel')!
    const own = mergeDraft(gearSchema, {
      componentTypes: [
        { key: 'personal.wheel', parentKey: 'bike.wheel', scope: 'bike', labelDe: 'Rad', labels: { de: 'Rad' } },
      ] as never,
      templates: [{ ...wheel, key: 'personal.copy' }] as never,
    })
    expect(withType(own, 'personal.wheel').templateKey).toBe('bike.wheel')
    const only = { ...own, templates: own.templates?.filter(template => template.key === 'personal.copy') }
    expect(withType(only, 'personal.wheel').templateKey).toBe('personal.copy')
  })
})
