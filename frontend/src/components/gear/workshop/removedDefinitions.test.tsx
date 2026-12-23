import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen } from '@testing-library/react'
import type { ReactElement } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { WorkshopIdentityInput } from '@/api/workshop'
import { i18n } from '@/i18n/i18n'
import type { EffectiveGearSchema } from '@/lib/gearSchema'
import { gearTypeOptionsForScope } from '@/lib/gearSchemaHelpers'
import { gearSchema } from '@/lib/generatedGearSchema'
import { fakeRow } from '@/test/workshopFakeServer'
import { fromInventory } from './catalog/capture'
import { mergeDraft } from './catalog/model'
import { partTypeOptions, renewedIdentity, technicalFields, withRecorded } from './editor/catalog'
import { EquipmentEditor } from './equipment/EquipmentEditor'
import { PartEditor } from './PartEditor'

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))
vi.mock('@/lib/auth', () => ({ isAuthenticated: () => false, apiFetch: vi.fn() }))

const at = '2026-03-19T13:00:00Z'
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
function show(ui: ReactElement) {
  const client = new QueryClient()
  client.setQueryData(['gear-schema', 0], { schema: deleted, etag: 'w1' })
  render(<QueryClientProvider client={client}>{ui}</QueryClientProvider>)
}
const sent = (review: { mock: { calls: unknown[][] } }) =>
  (review.mock.calls[0][0] as { data: { identity: WorkshopIdentityInput } }[])[0].data.identity

beforeEach(async () => {
  await i18n.changeLanguage('en')
})

describe('an own type and own fields that were deleted', () => {
  it.each([
    ['type and fields', saddle],
    ['fields', row('part', 'bike.saddle', ['bike.saddle'])],
  ])('stay with a part: %s', (_, part) => {
    const review = vi.fn()
    show(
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
    expect(screen.queryByDisplayValue(/personal\./)).not.toBeInTheDocument()
    expect(document.body).not.toHaveTextContent('personal.')
    expect(screen.getByDisplayValue('Wax')).toBeInTheDocument()
    fireEvent.change(screen.getByRole('textbox', { name: /Depth/ }), { target: { value: '25' } })
    fireEvent.click(screen.getByRole('button', { name: 'Review changes' }))
    expect(sent(review)).toMatchObject({
      typeKey: part.typeKey,
      attributes: { [depth.key]: { value: 25, unit: 'mm' }, [mode.key]: 'personal.wax' },
    })
  })

  it('stay with equipment', () => {
    const review = vi.fn()
    show(
      <EquipmentEditor
        intent="edit"
        row={row('gear', 'personal.tourer', ['personal.tourer', 'bike.road', 'bike'])}
        at={at}
        zone="UTC"
        onReview={review}
        onClose={vi.fn()}
      />,
    )
    expect(screen.queryByDisplayValue(/personal\./)).not.toBeInTheDocument()
    fireEvent.change(screen.getByRole('textbox', { name: /Depth/ }), { target: { value: '25' } })
    fireEvent.click(screen.getByRole('button', { name: 'Review changes' }))
    expect(sent(review)).toMatchObject({
      typeKey: 'personal.tourer',
      attributes: { [depth.key]: { value: 25, unit: 'mm' }, [mode.key]: 'personal.wax' },
    })
  })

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
