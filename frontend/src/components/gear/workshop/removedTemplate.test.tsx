import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, within } from '@testing-library/react'
import type { ReactElement } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { WorkshopIdentityInput } from '@/api/workshop'
import { i18n } from '@/i18n/i18n'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import { gearSchema } from '@/lib/generatedGearSchema'
import { fakeRow } from '@/test/workshopFakeServer'
import { transfer } from './apply/transfer'
import { withType } from './editor/catalog'
import { EquipmentEditor } from './equipment/EquipmentEditor'
import { PartEditor } from './PartEditor'

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))
vi.mock('@/lib/auth', () => ({ isAuthenticated: () => false, apiFetch: vi.fn() }))

const at = '2026-03-19T13:00:00Z'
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

function row(kind: 'gear' | 'part', typeKey: string) {
  const attributes = kind === 'part' ? { [field.key]: { value: 30, unit: 'mm' } } : {}
  const template = kit(kind, typeKey)
  const definition = { target: { kind, id: 'a' }, typeKey, typePath: [typeKey], template }
  return fakeRow(kind, 'a', 'Item', typeKey, {
    scope: 'bike',
    identity: { name: 'Item', typeKey, templateKey: template.key, attributes, definition } as never,
  })
}
function show(schema: EffectiveGearSchema, ui: ReactElement) {
  const client = new QueryClient()
  client.setQueryData(['gear-schema', 0], { schema, etag: 'w1' })
  render(<QueryClientProvider client={client}>{ui}</QueryClientProvider>)
}
const sent = (review: { mock: { calls: unknown[][] } }) =>
  (review.mock.calls[0][0] as { data: { identity: WorkshopIdentityInput } }[])[0].data.identity

beforeEach(async () => {
  await i18n.changeLanguage('en')
})

describe.each([
  ['deleted', base],
  ['assigned to another type', reassigned],
])('an own template that was %s', (_, schema) => {
  it('stays with a part and its fields', () => {
    const review = vi.fn()
    const part = row('part', 'bike.saddle')
    show(
      schema,
      <PartEditor
        intent="edit"
        row={part}
        equipment={[]}
        inventory={[part]}
        at={at}
        zone="UTC"
        renderTime={() => null}
        onCancel={vi.fn()}
        onReview={review}
      />,
    )
    const select = screen.getByLabelText('Assembly template')
    expect(select).toHaveValue('personal.part')
    expect(within(select).getByRole('option', { name: 'Own part layout' })).toBeInTheDocument()
    fireEvent.change(screen.getByRole('textbox', { name: /Depth/ }), { target: { value: '25' } })
    fireEvent.click(screen.getByRole('button', { name: 'Review changes' }))
    expect(sent(review)).toMatchObject({
      templateKey: 'personal.part',
      attributes: { [field.key]: { value: 25, unit: 'mm' } },
    })
  })

  it('stays with equipment', () => {
    const review = vi.fn()
    show(
      schema,
      <EquipmentEditor
        intent="edit"
        row={row('gear', 'bike')}
        at={at}
        zone="UTC"
        onReview={review}
        onClose={vi.fn()}
      />,
    )
    fireEvent.click(screen.getByRole('button', { name: 'Review changes' }))
    expect(screen.queryByText(/personal\./)).not.toBeInTheDocument()
    expect(sent(review)).toMatchObject({ templateKey: 'personal.gear' })
  })

  it('still lets a stored part take over its fields', () => {
    const existing = row('part', 'bike.saddle')
    const source = { ...row('part', 'bike.saddle'), attributes: { [field.key]: { value: 40, unit: 'mm' } } }
    const result = transfer(
      {
        schema,
        target: existing.target,
        existing,
        source,
        identity: { name: 'Item', typeKey: 'bike.saddle', templateKey: 'personal.part' },
        at,
        zone: 'UTC',
        language: 'en',
        operations: [],
      } as never,
      { sourceFields: [field.key] },
    )
    expect(result.attributes).toEqual({ [field.key]: { value: 40, unit: 'mm' } })
  })

  it('is not offered for a new part', () => {
    expect(withType(schema, 'bike.saddle').templateKey).not.toBe('personal.part')
  })
})
