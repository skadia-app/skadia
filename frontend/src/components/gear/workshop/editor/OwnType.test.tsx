import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import type { PersonalCatalog } from '@/lib/gearSchema'
import { gearSchema } from '@/lib/generatedGearSchema'
import { pick } from '@/test/picker'
import { mergeDraft } from '../catalog/model'
import { PartEditor } from '../PartEditor'
import type { CatalogChange } from './OwnType'

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ units: 'metric', locale: 'en' }) }))
vi.mock('@/lib/auth', () => ({ isAuthenticated: () => false, apiFetch: vi.fn() }))

beforeEach(async () => {
  await i18n.changeLanguage('en')
})

function show() {
  const review = vi.fn()
  const onCatalog = vi.fn<CatalogChange>()
  const client = new QueryClient()
  client.setQueryData(['gear-schema', 0], { schema: gearSchema, etag: 'w1' })
  render(
    <QueryClientProvider client={client}>
      <PartEditor
        at="2026-03-19T13:00:00Z"
        intent="create"
        equipment={[]}
        inventory={[]}
        onCancel={vi.fn()}
        onReview={review}
        onCatalog={onCatalog}
        renderTime={() => null}
      />
    </QueryClientProvider>,
  )
  // The page saves the catalog change; the refreshed schema then carries it.
  function save() {
    const [add, saved] = onCatalog.mock.lastCall ?? []
    if (!add || !saved) throw new Error('no catalog change')
    const catalog: PersonalCatalog = add({})
    act(() => {
      client.setQueryData(['gear-schema', 0], { schema: mergeDraft(gearSchema, catalog), etag: 'w2' })
    })
    act(() => saved())
    return catalog
  }
  return { review, onCatalog, save }
}
const set = (name: string | RegExp, value: string) =>
  fireEvent.change(screen.getByLabelText(name), { target: { value } })
const submit = () => fireEvent.click(screen.getByRole('button', { name: 'Review changes' }))

describe('Own part types in the part editor', () => {
  it('creates a personal type with defaults and fields and selects it once saved', () => {
    const { review, onCatalog, save } = show()
    fireEvent.click(screen.getByRole('button', { name: 'Own type' }))
    set('Type name', 'Inverted shock')
    pick('Group', 'Shock')
    // The group's own defaults come first; a subtype of the group can be chosen instead.
    const defaults = screen.getByRole('combobox', { name: 'Take defaults from' })
    expect(defaults).toHaveValue('Shock')
    fireEvent.focus(defaults)
    expect(
      within(screen.getByRole('listbox'))
        .getAllByRole('option')
        .map(option => option.textContent),
    ).toEqual([
      expect.stringMatching(/^Shock/),
      expect.stringMatching(/^Air shock.*Shock$/),
      expect.stringMatching(/^Coil shock.*Shock$/),
    ])
    fireEvent.blur(defaults)
    set('More fields, separated by commas', 'Compound, Compound, Casing')
    fireEvent.click(screen.getByRole('button', { name: 'Create type' }))
    expect(onCatalog).toHaveBeenCalledOnce()
    const catalog = save()
    const type = catalog.componentTypes?.[0]
    expect(type).toMatchObject({ labelDe: 'Inverted shock', parentKey: 'bike.shock' })
    expect(catalog.attributes?.map(field => field.labelDe)).toEqual(['Compound', 'Casing'])
    expect(type?.attributeKeys).toEqual(catalog.attributes?.map(field => field.key))
    set(/^Name$/, 'Spare inverted shock')
    submit()
    expect(review.mock.lastCall?.[0][0]).toMatchObject({
      kind: 'create',
      data: { identity: { typeKey: type?.key, name: 'Spare inverted shock' } },
    })
  })

  it('lists a type without a group under other parts, without defaults', () => {
    const { onCatalog, save } = show()
    fireEvent.click(screen.getByRole('button', { name: 'Own type' }))
    set('Type name', 'Trailer hitch')
    expect(screen.getByRole('combobox', { name: 'Group' })).toHaveValue('Other parts (no defaults)')
    expect(screen.queryByRole('combobox', { name: 'Take defaults from' })).toBeNull()
    pick('Group', 'Chain')
    // A group without subtypes needs no further choice.
    expect(screen.queryByRole('combobox', { name: 'Take defaults from' })).toBeNull()
    pick('Group', 'Other parts')
    fireEvent.click(screen.getByRole('button', { name: 'Create type' }))
    expect(onCatalog).toHaveBeenCalledOnce()
    expect(save().componentTypes?.[0]).not.toHaveProperty('parentKey')
  })

  it('remembers own field names for the type and keeps their values as type fields', () => {
    const { review, onCatalog, save } = show()
    const input = screen.getByRole('combobox', { name: 'Type' })
    fireEvent.focus(input)
    fireEvent.change(input, { target: { value: 'Chain' } })
    fireEvent.click(screen.getAllByRole('option', { name: /^Chain/i })[0])
    fireEvent.click(screen.getByRole('button', { name: 'Add custom field' }))
    set('Field name', 'Coating')
    set('Value', 'nickel')
    fireEvent.click(screen.getByRole('button', { name: /^Remember field names for Chain/ }))
    expect(onCatalog).toHaveBeenCalledOnce()
    const catalog = save()
    const [field] = catalog.attributes ?? []
    expect(field).toMatchObject({ labelDe: 'Coating', valueType: 'string' })
    expect(catalog.componentOverrides?.['bike.chain']?.attributeKeys).toEqual([field.key])
    set(/^Name$/, 'Spare chain')
    submit()
    const identity = review.mock.lastCall?.[0][0].data.identity
    expect(identity.attributes[field.key]).toBe('nickel')
    expect(identity.freeFields).toEqual([])
  })
})
