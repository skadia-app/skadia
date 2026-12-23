import { beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import { gearTypeOptionsForScope } from '@/lib/gearSchemaHelpers'
import { gearSchema } from '@/lib/generatedGearSchema'
import { fakeRow } from '@/test/workshopFakeServer'
import { fromInventory } from './catalog/capture'
import { mergeDraft } from './catalog/model'
import { partTypeOptions, renewedIdentity, technicalFields, withRecorded } from './editor/catalog'

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))
vi.mock('@/lib/auth', () => ({ isAuthenticated: () => false, apiFetch: vi.fn() }))

const label = (text: string) => ({ labels: { de: text, en: text, fr: text, it: text, es: text }, labelDe: text })
const depth = { key: 'personal.depth', ...label('Depth'), valueType: 'unit_number', allowedUnits: ['mm'] }
const mode = { key: 'personal.mode', ...label('Mode'), valueType: 'enum', optionSetKey: 'personal.modes' }
const modes = { key: 'personal.modes', options: [{ key: 'personal.wax', ...label('Wax') }] }
const attributes = { [depth.key]: { value: 30, unit: 'mm' }, [mode.key]: 'personal.wax' }

// The catalog names a deleted type as a hidden one; deleted fields and options are only recorded with the item.
const deleted = {
  ...gearSchema,
  gearTypes: [
    ...gearSchema.gearTypes,
    {
      ...gearSchema.gearTypes.find(type => type.key === 'bike.road'),
      key: 'personal.tourer',
      ...label('Tourer'),
      parentKey: 'bike.road',
      attributeKeys: [],
      hidden: true,
    },
  ],
  componentTypes: [
    ...(gearSchema.componentTypes ?? []),
    { key: 'personal.saddle', ...label('Own saddle'), parentKey: 'bike.saddle', hidden: true },
  ],
} as unknown as EffectiveGearSchema

function row(kind: 'gear' | 'part', typeKey: string, typePath: string[]) {
  return fakeRow(kind, 'a', 'Item', typeKey, {
    scope: 'bike',
    attributes,
    identity: {
      name: 'Item',
      typeKey,
      scope: kind === 'gear' ? 'bike' : undefined,
      attributes,
      definition: { target: { kind, id: 'a' }, typeKey, typePath },
      fields: { [depth.key]: depth, [mode.key]: mode },
      optionSets: { [modes.key]: modes },
    } as never,
  })
}
const saddle = row('part', 'personal.saddle', ['personal.saddle', 'bike.saddle'])
beforeEach(async () => {
  await i18n.changeLanguage('en')
})

describe('an own type and own fields that were deleted', () => {
  it('do not follow the part to another type', () => {
    const fields = technicalFields(withRecorded(deleted, saddle, { typeKey: 'bike.saddle' }), {
      typeKey: 'bike.saddle',
      attributes,
    })
    expect(fields.map(field => field.key)).not.toContain(depth.key)
  })

  it('are not offered for anything new', () => {
    const parts = partTypeOptions(deleted, 'en', i18n.t)
    expect(parts.map(type => type.key)).not.toContain('personal.saddle')
    expect(parts.map(type => type.displayLabel).join()).not.toContain('Own saddle')
    expect(gearTypeOptionsForScope(deleted, 'bike', 'en').map(type => type.value)).not.toContain('personal.tourer')
    expect(renewedIdentity(deleted, saddle).typeKey).toBe('bike.saddle')
    expect(fromInventory(deleted, saddle, [], {})[0]).toMatchObject({ componentType: 'bike.saddle' })
    const editable = mergeDraft(deleted, {})
    expect(
      [...editable.gearTypes, ...(editable.componentTypes ?? [])].filter(type => type.key.startsWith('personal.')),
    ).toEqual([])
  })
})
