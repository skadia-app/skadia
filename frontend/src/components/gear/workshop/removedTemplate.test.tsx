import { beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import { gearSchema } from '@/lib/generatedGearSchema'
import { withType } from './editor/catalog'

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))
vi.mock('@/lib/auth', () => ({ isAuthenticated: () => false, apiFetch: vi.fn() }))

const label = (text: string) => ({ labels: { de: text, en: text, fr: text, it: text, es: text }, labelDe: text })
const field = { key: 'test.depth', ...label('Depth'), valueType: 'unit_number', allowedUnits: ['mm'] }
const kit = (kind: 'gear' | 'part', type: string) => ({
  key: `personal.${kind}`,
  ...label(`Own ${kind} layout`),
  [kind === 'gear' ? 'gearType' : 'componentType']: type,
  attributeKeys: [field.key],
  slots: [],
})
const base = { ...gearSchema, attributes: [...gearSchema.attributes, field] } as unknown as EffectiveGearSchema
const reassigned = {
  ...base,
  templates: [...(base.templates ?? []), kit('gear', 'shoes'), kit('part', 'bike.chain')],
} as EffectiveGearSchema

beforeEach(async () => {
  await i18n.changeLanguage('en')
})

describe.each([
  ['deleted', base],
  ['assigned to another type', reassigned],
])('an own template that was %s', (_, schema) => {
  it('is not offered for a new part', () => {
    expect(withType(schema, 'bike.saddle').templateKey).not.toBe('personal.part')
  })
})
