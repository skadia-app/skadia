import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen } from '@testing-library/react'
import type { ReactElement } from 'react'
import { beforeEach, expect, it, vi } from 'vitest'
import type { WorkshopIdentityInput } from '@/api/workshop'
import { i18n } from '@/i18n/i18n'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import { gearSchema } from '@/lib/generatedGearSchema'
import { fakeRow } from '@/test/workshopFakeServer'
import { ApplyTemplate } from './apply/ApplyTemplate'
import { EquipmentEditor } from './equipment/EquipmentEditor'
import { PartEditor } from './PartEditor'

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))
vi.mock('@/lib/auth', () => ({ isAuthenticated: () => false, apiFetch: vi.fn() }))

const at = '2026-03-19T13:00:00Z'
const mm = { valueType: 'unit_number', allowedUnits: ['mm'] } as const
const label = (text: string) => ({ labels: { de: text, en: text, fr: text, it: text, es: text }, labelDe: text })
const fields = [
  { key: 'test.depth', ...label('Depth'), ...mm },
  {
    key: 'test.size',
    ...label('Size'),
    valueType: 'geometry',
    subfields: [{ key: 'width', ...label('Width'), ...mm }],
  },
]
const keys = fields.map(field => field.key)
const template = {
  key: 'test.kit',
  gearType: 'bike',
  ...label('Kit'),
  attributeKeys: keys,
  slots: [],
}
const schema = {
  ...gearSchema,
  attributes: [...gearSchema.attributes, ...fields],
  gearTypes: gearSchema.gearTypes.map(type => (type.key === 'bike' ? { ...type, attributeKeys: keys } : type)),
  componentTypes: gearSchema.componentTypes?.map(type =>
    type.key === 'bike.saddle' ? { ...type, attributeKeys: keys } : type,
  ),
  templates: [...(gearSchema.templates ?? []), template],
} as unknown as EffectiveGearSchema
const recorded = { 'test.depth': { value: 30, unit: 'mm' }, 'test.size': { width: { value: 20, unit: 'mm' } } }

beforeEach(async () => {
  await i18n.changeLanguage('en')
})
function show(ui: ReactElement) {
  const client = new QueryClient()
  client.setQueryData(['gear-schema', 0], { schema, etag: 'w1' })
  render(<QueryClientProvider client={client}>{ui}</QueryClientProvider>)
}
function row(kind: 'gear' | 'part', typeKey: string) {
  const identity = { name: 'Item', typeKey, attributes: recorded, definition: { target: { kind, id: 'a' }, typeKey } }
  return fakeRow(kind, 'a', 'Item', typeKey, {
    scope: 'bike',
    identity: { ...identity, scope: kind === 'gear' ? 'bike' : undefined },
  })
}
/** Every number of the form is typed and cleared again, which leaves its unit behind. */
function clearNumbers() {
  const inputs = ['Depth', 'Width'].map(name => screen.getByRole('textbox', { name: new RegExp(name) }))
  for (const input of inputs) for (const value of ['25', '']) fireEvent.change(input, { target: { value } })
}
const send = (name: string) => fireEvent.click(screen.getByRole('button', { name }))
const attributes = (review: { mock: { calls: unknown[][] } }) =>
  (review.mock.calls[0][0] as { data: { identity: WorkshopIdentityInput } }[])[0].data.identity.attributes
const time = { at, zone: 'UTC', renderTime: () => null, onCancel: vi.fn() }

it('removes the cleared numbers of a part', () => {
  const review = vi.fn()
  const part = row('part', 'bike.saddle')
  show(<PartEditor {...time} intent="edit" row={part} equipment={[]} inventory={[part]} onReview={review} />)
  clearNumbers()
  send('Review changes')
  expect(attributes(review)).toEqual({})
})

it('removes the cleared numbers of equipment', () => {
  const review = vi.fn()
  show(
    <EquipmentEditor intent="edit" row={row('gear', 'bike')} at={at} zone="UTC" onReview={review} onClose={vi.fn()} />,
  )
  clearNumbers()
  send('Review changes')
  expect(attributes(review)).toEqual({})
})

it('does not apply a template with a number that cannot be read', () => {
  const review = vi.fn()
  show(<ApplyTemplate {...time} equipment={[]} inventory={[]} template={schema.templates!.at(-1)!} onReview={review} />)
  fireEvent.change(screen.getByLabelText('Apply to'), { target: { value: 'new' } })
  fireEvent.change(screen.getAllByLabelText('Name')[0], { target: { value: 'Kit' } })
  const depth = screen.getByRole('textbox', { name: /Depth/ })
  fireEvent.change(depth, { target: { value: '12,5x' } })
  send('Review changes')
  expect(review).not.toHaveBeenCalled()
  expect(depth).toHaveFocus()
  fireEvent.change(depth, { target: { value: '12,5' } })
  send('Review changes')
  expect(attributes(review)).toEqual({ 'test.depth': { value: 12.5, unit: 'mm' } })
})

it('leaves numbers cleared while a template is applied empty', () => {
  const review = vi.fn()
  show(<ApplyTemplate {...time} equipment={[]} inventory={[]} template={schema.templates!.at(-1)!} onReview={review} />)
  fireEvent.change(screen.getByLabelText('Apply to'), { target: { value: 'new' } })
  fireEvent.change(screen.getAllByLabelText('Name')[0], { target: { value: 'Kit' } })
  clearNumbers()
  send('Review changes')
  expect(attributes(review)).toEqual({})
})
