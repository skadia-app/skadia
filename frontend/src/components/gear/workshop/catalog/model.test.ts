import { describe, expect, it } from 'vitest'
import { gearSchema } from '@/lib/generatedGearSchema'
import type { PersonalCatalog } from '@/lib/gearSchema'
import { catalogChange, copyTemplate, mergeDraft, removeEntry, type Template } from './model'
import { defaultsForType } from './defaults'
import { validate } from './validate'

const bike = gearSchema.templates!.find(t => t.key === 'bike')!
const own: PersonalCatalog = {
  componentTypes: [{ key: 'personal.seat', parentKey: 'watercraft.seat', labelDe: 'Sitz' }],
  componentOverrides: { 'bike.tire': { attributeKeys: ['personal.note'] } },
  attributes: [{ key: 'personal.note', labelDe: 'Notiz', valueType: 'string' }],
}
describe('Catalog draft', () => {
  it('copies independent nested slot settings and submits only the complete personal layer', () => {
    const t = copyTemplate(bike)
    expect(t.key).toMatch(/^personal\./)
    t.labels = { de: 'Winter' }
    t.slots.find(s => s.key === 'wheel_front')!.projects!.tire = 'winter'
    expect(bike.slots.find(s => s.key === 'wheel_front')!.projects!.tire).toBe('tire_front')
    const draft = { ...own, templates: [t] }
    expect(validate(gearSchema, draft)).toEqual([])
    expect(catalogChange(draft)).toMatchObject({
      kind: 'catalog',
      target: { kind: 'account' },
      data: { catalog: { ...own, templates: [t] } },
    })
    expect(gearSchema.templates).not.toContain(t)
  })
  it('reports distinct catalog, field and slot problems in their original order', () => {
    const draft: PersonalCatalog = {
      attributes: [
        {
          key: 'personal.invalid',
          labelDe: '',
          valueType: 'unit_number',
          unitGroup: 'unknown',
          showWhen: { field: 'personal.absent', value: 'x' },
        },
      ],
      optionValues: { 'personal.absentOptions': [] },
      gearOverrides: { bike: { attributeKeys: ['personal.absent'], attributeDefaults: { 'personal.absent': 'x' } } },
      componentOverrides: {
        'bike.spoke': { attributeKeys: ['personal.absent'], attributeDefaults: { quantity: 'wrong' } },
      },
      templates: [
        {
          key: 'personal.layout',
          labels: { de: 'Vorlage' },
          gearType: 'bike',
          slots: [
            {
              key: 'shared',
              componentType: 'bike.tire',
              alternative: 'single',
              when: [{ ref: 'personal.absent', values: ['x'] }],
              speedAttribute: 'personal.absent',
              requiresClosed: ['missing'],
              projects: { foo: 'bar' },
            },
          ],
        },
      ],
    }
    const original = structuredClone(draft)
    const problems = validate(gearSchema, draft)
    expect(problems.map(p => [p.code, p.key, p.ref])).toEqual([
      ['name', 'personal.invalid', undefined],
      ['reference', 'personal.absentOptions', undefined],
      ['reference', 'personal.invalid', 'personal.absent'],
      ['unit', 'personal.invalid', undefined],
      ['reference', 'bike', 'personal.absent'],
      ['defaults', 'bike', 'personal.absent'],
      ['reference', 'bike.spoke', 'personal.absent'],
      ['defaults', 'bike.spoke', 'quantity'],
      ['condition', 'shared', 'personal.absent'],
      ['closure', 'shared', undefined],
      ['nesting', 'shared', undefined],
      ['alternative', 'personal.layout', undefined],
    ])
    expect(validate(gearSchema, draft)).toEqual(problems)
    expect(draft).toEqual(original)
  })
  it('rejects broken references after removal and self-referencing parent chains', () => {
    const schema = { ...mergeDraft(gearSchema, own), personal: own }
    const removed = removeEntry(own, 'attributes', 'personal.note')
    expect(validate(schema, removed).map(e => e.code)).toContain('reference')
    const cycle = { ...own, componentTypes: [{ ...own.componentTypes![0], parentKey: 'personal.seat' }] }
    expect(validate(schema, cycle).map(e => e.code)).toContain('cycle')
    expect(own.attributes).toHaveLength(1)
  })
  it('distinguishes existing stable keys from names, protecting system keys', () => {
    const template: Template = { ...bike, key: 'bike' }
    expect(validate(gearSchema, { templates: [template] }).map(e => e.code)).toContain('key')
    const copy = { ...copyTemplate(bike), labels: { de: 'Winter' } }
    expect(validate(gearSchema, { templates: [copy, { ...copy }] }).map(e => e.code)).toContain('key')
    expect(validate(gearSchema, { templates: [copy, { ...copy, key: 'personal.second' }] })).toEqual([])
  })
  it('blocks conflicting positions and unknown conditions before the request', () => {
    const t = copyTemplate(bike)
    t.labels = { de: 'Winter' }
    t.slots.push({ ...t.slots[0], when: [{ ref: 'unknown', values: ['none'] }] })
    expect(validate(gearSchema, { templates: [t] }).map(e => e.code)).toEqual(
      expect.arrayContaining(['position', 'condition']),
    )
  })
})
describe('Personal defaults', () => {
  it('inherits tasks by key, keeping sibling defaults and preferring more specific personal overrides', () => {
    const task = (key: string, limit: number) => ({
      key,
      labels: { de: 'Kontrolle' },
      conditions: [{ metric: 'elapsed_days', limit }],
    })
    const schema = mergeDraft(
      {
        ...gearSchema,
        componentTypes: [
          { key: 'root', labelDe: 'Teil', workshop: { tasks: [task('day', 100), task('second', 20)] } },
          { key: 'child', labelDe: 'Rolle', parentKey: 'root', workshop: { tasks: [task('day', 50)] } },
        ],
      },
      {
        componentOverrides: {
          root: { workshop: { tasks: [task('day', 7), task('clean', 11)] } },
          child: { workshop: { tasks: [task('day', 8)] } },
        },
      },
    )
    expect(defaultsForType(schema, 'child').tasks).toEqual([task('day', 8), task('clean', 11), task('second', 20)])
    expect(schema.componentTypes?.[0].workshop?.tasks?.[0]).toEqual(task('day', 100))
  })
  it('rejects incompatible unit defaults and visibility links that do not exist on the part', () => {
    const bad = {
      attributes: [
        {
          key: 'personal.width',
          labelDe: 'Breite',
          valueType: 'unit_number',
          unitGroup: 'length',
          showWhen: { field: 'personal.unknown', value: 'x' },
        },
      ],
      componentOverrides: {
        'bike.spoke': {
          attributeKeys: ['personal.width'],
          attributeDefaults: { 'personal.width': { value: null, unit: 'kg' } },
        },
      },
    }
    expect(validate(gearSchema, bad).map(e => e.code)).toEqual(expect.arrayContaining(['reference', 'unit']))
  })
})

it('accepts a personal remote position only on a bike or handlebar, including subtypes', () => {
  const slot = { key: 'clamp', componentType: 'bike.handlebar_remote', multiple: true }
  const template = { key: 'personal.clamp', labels: { de: 'Halterung' }, slots: [slot] }
  const check = (target: Pick<Template, 'gearType' | 'componentType'>) =>
    validate(gearSchema, {
      templates: [{ ...template, ...target }],
      componentTypes: [{ key: 'personal.bar', parentKey: 'bike.handlebar', labelDe: 'Lenker' }],
    })
  expect(check({ gearType: 'bike.road' })).toEqual([])
  expect(check({ componentType: 'personal.bar' })).toEqual([])
  expect(check({ componentType: 'bike.frame' })).toContainEqual(expect.objectContaining({ code: 'target' }))
  expect(check({ gearType: 'shoes' })).toContainEqual(expect.objectContaining({ code: 'target' }))
})
