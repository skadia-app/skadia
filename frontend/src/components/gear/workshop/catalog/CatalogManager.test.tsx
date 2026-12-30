import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { WorkshopRow } from '@/api/workshop'
import { i18n } from '@/i18n/i18n'
import { gearSchema } from '@/lib/generatedGearSchema'
import { apiFetch } from '@/lib/auth'
import { resetAuthSession } from '@/lib/authSession'
import { fakeRow } from '@/test/workshopFakeServer'
import { pick } from '@/test/picker'
import { CatalogManager } from './CatalogManager'
import { mergeDraft, type Template } from './model'

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ units: 'metric' }) }))
vi.mock('@/lib/auth', () => ({ apiFetch: vi.fn(), isAuthenticated: () => true }))
const own = { attributes: [{ key: 'personal.finish', labelDe: 'Finish', valueType: 'string' }] }
const bike = gearSchema.templates!.find(v => v.key === 'bike')!
const schema = mergeDraft(
  { ...gearSchema, templates: [bike, ...gearSchema.templates!.filter(t => t.componentType)] },
  own,
)
beforeEach(async () => {
  await i18n.changeLanguage('en')
  // A new session also drops the draft an earlier test left open.
  resetAuthSession()
  vi.mocked(apiFetch).mockImplementation(async () => Response.json(schema, { headers: { ETag: '"catalog"' } }))
})
async function show(rows: { equipment?: WorkshopRow[]; inventory?: WorkshopRow[] } = {}) {
  const review = vi.fn(),
    apply = vi.fn()
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const view = (revision: string) => (
    <QueryClientProvider client={client}>
      <CatalogManager revision={revision} onReview={review} onApply={apply} {...rows} />
    </QueryClientProvider>
  )
  const { rerender, unmount } = render(view('r1'))
  await screen.findByRole('searchbox')
  return { review, apply, unmount, changeRevision: () => rerender(view('r2')) }
}
const click = (name: string) => fireEvent.click(screen.getByRole('button', { name }))
const set = (name: string, value: string) => fireEvent.change(screen.getByLabelText(name), { target: { value } })
describe('Personal catalog', () => {
  it('passes saved templates to application and copies groups into an independent draft for review', async () => {
    const { review, apply } = await show()
    fireEvent.click(screen.getAllByRole('button', { name: 'Use template' })[0])
    expect(apply).toHaveBeenCalledWith(bike)
    fireEvent.click(screen.getAllByRole('button', { name: 'Copy as personal template' })[0])
    set('Name', 'Winter')
    fireEvent.click(screen.getByText('Display groups'))
    click('Add group')
    fireEvent.change(screen.getAllByLabelText('Group').at(-1)!, { target: { value: 'Grip' } })
    click('Review changes')
    expect(review).toHaveBeenCalledWith(
      [
        expect.objectContaining({
          kind: 'catalog',
          data: {
            catalog: {
              ...own,
              templates: [
                expect.objectContaining({
                  key: expect.stringMatching(/^personal\./),
                  slots: bike.slots,
                  groups: expect.objectContaining({ ...bike.groups }),
                }),
              ],
            },
          },
        }),
      ],
      'r1',
      expect.any(Function),
    )
    const copy = review.mock.calls[0][0][0].data.catalog.templates[0]
    expect(Object.values(copy.groups)).toContainEqual({ de: 'Grip', en: 'Grip' })
    expect(copy.labels).toEqual({ de: 'Winter', en: 'Winter' })
    expect(Object.values(bike.groups ?? {})).not.toContainEqual({ de: 'Grip', en: 'Grip' })
  })
  it('keeps a draft usable after other workshop changes and saves it on top of the newest state', async () => {
    const { review, changeRevision } = await show()
    click('Part types')
    click('New part type')
    set('Name', 'Travel set')
    changeRevision()
    await waitFor(() => expect(screen.getByRole('button', { name: 'Review changes' })).toBeEnabled())
    expect(screen.queryByRole('alert')).toBeNull()
    click('Review changes')
    expect(review).toHaveBeenCalledWith([expect.objectContaining({ kind: 'catalog' })], 'r2', expect.any(Function))
  })
  it('keeps entered values but blocks a draft once the catalog changed elsewhere', async () => {
    const { review, changeRevision } = await show()
    click('Part types')
    click('New part type')
    set('Name', 'Travel set')
    pick('Takes details from', 'Spoke')
    vi.mocked(apiFetch).mockImplementation(async () => Response.json(schema, { headers: { ETag: '"other"' } }))
    changeRevision()
    expect(await screen.findByRole('alert')).toHaveTextContent('Your catalog was changed elsewhere')
    expect(screen.getByLabelText('Name')).toHaveValue('Travel set')
    expect(screen.getByRole('button', { name: 'Review changes' })).toBeDisabled()
    expect(review).not.toHaveBeenCalled()
  })
  it('shows the saved entry although an earlier search would hide it', async () => {
    const { review, changeRevision } = await show()
    click('Part types')
    fireEvent.change(screen.getByRole('searchbox'), { target: { value: 'chain' } })
    click('New part type')
    set('Name', 'Travel set')
    click('Review changes')
    const [[change], , saved] = review.mock.calls[0]
    const next = mergeDraft(schema, change.data.catalog)
    vi.mocked(apiFetch).mockImplementation(async () => Response.json(next, { headers: { ETag: '"saved"' } }))
    changeRevision()
    act(() => saved())
    expect(screen.getByText('“Travel set” is saved.')).toBeInTheDocument()
    expect((await screen.findByText('Travel set')).closest('li')).toHaveFocus()
    expect(screen.getByRole('searchbox')).toHaveValue('')
  })
  it('creates a personal list and validates missing choices before submitting it with the field', async () => {
    const { review } = await show()
    click('Fields')
    click('New field')
    set('Field name', 'Finish style')
    set('Field type', 'enum')
    click('Review changes')
    expect(screen.getByRole('alert')).toHaveTextContent('Finish style · Add at least one option.')
    expect(review).not.toHaveBeenCalled()
    click('Add option')
    set('Option', 'Matte')
    click('Review changes')
    const catalog = review.mock.calls[0][0][0].data.catalog
    expect(catalog.attributes).toEqual([
      ...own.attributes,
      expect.objectContaining({ valueType: 'enum', optionSetKey: catalog.optionSets[0].key }),
    ])
    expect(catalog.optionSets[0].options[0].labelDe).toBe('Matte')
  })
  it('keeps an unsaved draft across views, warns before the page closes and asks before discarding it', async () => {
    const { unmount } = await show()
    click('Part types')
    click('New part type')
    set('Name', 'Travel set')
    unmount()
    const leave = new Event('beforeunload', { cancelable: true })
    window.dispatchEvent(leave)
    expect(leave.defaultPrevented).toBe(true)
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={client}>
        <CatalogManager revision="r1" onReview={vi.fn()} />
      </QueryClientProvider>,
    )
    expect(screen.getByLabelText('Name')).toHaveValue('Travel set')
    await waitFor(() => expect(screen.getByRole('button', { name: 'Cancel' })).toBeEnabled())
    click('Cancel')
    click('Keep editing')
    expect(screen.getByLabelText('Name')).toHaveValue('Travel set')
    click('Cancel')
    click('Discard')
    expect(await screen.findByRole('searchbox')).toBeInTheDocument()
    const later = new Event('beforeunload', { cancelable: true })
    window.dispatchEvent(later)
    expect(later.defaultPrevented).toBe(false)
  })
  it('does not review a rule with a number that cannot be read, even in a closed section', async () => {
    const { review } = await show()
    fireEvent.click(screen.getAllByRole('button', { name: 'Copy as personal template' })[0])
    set('Name', 'Winter')
    const position = screen.getByText('Brakes · Front brake').closest('details')!
    position.open = true
    fireEvent(position, new Event('toggle'))
    fireEvent.click(await within(position).findByRole('button', { name: 'Add maintenance task' }))
    fireEvent.change(within(position).getByLabelText('Task name'), { target: { value: 'Clean' } })
    const limit = within(position)
      .getAllByLabelText(/^Limit/)
      .at(-1)!
    fireEvent.change(limit, { target: { value: '500' } })
    const warning = within(position).getAllByLabelText('Warning threshold (%)').at(-1)!
    fireEvent.change(warning, { target: { value: '0,5x' } })
    position.open = false
    fireEvent(position, new Event('toggle'))
    click('Review changes')
    expect(review).not.toHaveBeenCalled()
    expect(position.open).toBe(true)
    expect(warning).toHaveFocus()
    expect(warning).toHaveValue('0,5x')
    fireEvent.change(warning, { target: { value: '0,5' } })
    click('Review changes')
    expect(review.mock.calls[0][0][0].data.catalog.templates[0].slots).toContainEqual(
      expect.objectContaining({ tasks: expect.arrayContaining([expect.objectContaining({ warningPercent: 0.5 })]) }),
    )
  })
  it('gives up the default with the field and says so', async () => {
    const { review } = await show()
    click('Part types')
    fireEvent.change(screen.getByRole('searchbox'), { target: { value: 'Saddle' } })
    fireEvent.click(screen.getAllByRole('button', { name: 'Customize' })[0])
    pick('Add field', 'Finish')
    fireEvent.click(screen.getByText('Default values'))
    await screen.findByRole('combobox', { name: 'Set a default value' })
    pick('Set a default value', 'Finish')
    click('Review changes')
    // A default without a value names the field it is about.
    expect(screen.getByRole('alert')).toHaveTextContent('Saddle · Finish · The default value does not fit')
    fireEvent.click(screen.getAllByRole('button', { name: 'Remove' })[0])
    expect(screen.getAllByRole('status')[0]).toHaveTextContent('The default value for Finish is removed')
    expect(screen.queryByRole('alert')).toBeNull()
    click('Review changes')
    expect(review.mock.calls[0][0][0].data.catalog.componentOverrides['bike.saddle']).toEqual({
      attributeKeys: [],
      attributeDefaults: {},
    })
  })
})

describe('Part type overview', () => {
  it('lists part types under their assembly groups with fields and default tasks', async () => {
    await show()
    fireEvent.click(screen.getByRole('button', { name: 'Part types' }))
    const headings = screen.getAllByRole('heading', { level: 4 }).map(item => item.textContent)
    expect(headings.length).toBeGreaterThan(1)
    expect(new Set(headings).size).toBe(headings.length)
    expect(headings).toContain('Bikes · Brakes')
    expect(screen.getAllByText('Fields and maintenance defaults').length).toBeGreaterThan(0)
  })
  it('finds part types by synonym, former side and group, and filters wear parts and consumables', async () => {
    await show()
    fireEvent.click(screen.getByRole('button', { name: 'Part types' }))
    const search = (value: string) => fireEvent.change(screen.getByRole('searchbox'), { target: { value } })
    const extend = () =>
      screen.queryAllByRole('button', { name: 'Customize' }).map(button => button.closest('li')!.textContent)
    search('Rear sprockets')
    expect(extend()).toEqual([expect.stringMatching(/^Cassette/)])
    search('Front tire')
    expect(extend()).toEqual([expect.stringMatching(/^Tire/)])
    search('Brakes')
    expect(extend()).toContainEqual(expect.stringMatching(/^Brake hose/))
    search('')
    set('Wear and consumables', 'consumable')
    expect(extend()).toEqual([expect.stringMatching(/^Tubeless sealant/)])
    set('Wear and consumables', 'wear')
    expect(extend()).toContainEqual(expect.stringMatching(/^Chain/))
    expect(extend()).not.toContainEqual(expect.stringMatching(/^Fork/))
  })
})

describe('Explanations before editing', () => {
  const rows = {
    equipment: [fakeRow('gear', 'g', 'Tourer', 'bike')],
    inventory: [
      fakeRow('part', 'a', 'Chain A', 'bike.chain', { attributes: { 'personal.finish': 'nickel' } }),
      fakeRow('part', 'b', 'Saddle B', 'bike.saddle'),
    ],
  }
  it('says where an entry is used and which parts a change affects, not what the page shows anyway', async () => {
    await show(rows)
    click('Part types')
    expect(screen.getByText(/Fields and default values apply to new parts/)).toBeInTheDocument()
    expect(screen.queryByText(/for example, has|decides which fields/)).not.toBeInTheDocument()
    fireEvent.change(screen.getByRole('searchbox'), { target: { value: 'Chain' } })
    const chain = screen.getByText('Chain').closest('li')!
    expect(chain).toHaveTextContent(/Used in: 1 part · template/)
    fireEvent.click(within(chain).getByRole('button', { name: 'Customize' }))
    expect(screen.getByText(/Used in: 1 part/)).toBeInTheDocument()
    expect(screen.getByText(/Fields and default values apply to new parts/)).toBeInTheDocument()
  })
  it('shows the kind of a field with an example value', async () => {
    await show(rows)
    click('Fields')
    expect(screen.getByText('Finish').closest('li')).toHaveTextContent('Text · for example nickel')
  })
  it.each([
    ['fork', 'seatpost'],
    ['fork', 'fork'],
  ])('keeps one shared position when capturing remote defaults %s and %s', async (first, second) => {
    const root = fakeRow('gear', 'bike', 'Trail bike', 'bike')
    const layout: Template = {
      key: 'personal.controls',
      labels: { de: 'Bedienelemente', en: 'Controls' },
      gearType: 'bike',
      groups: { controls: { de: 'Lenker', en: 'Handlebar' } },
      slots: [
        {
          key: 'personal.clamp',
          labels: { de: 'Schelle', en: 'Clamp' },
          componentType: 'bike.handlebar_remote',
          multiple: true,
          group: 'controls',
        },
      ],
    }
    root.identity!.definition.template = layout
    const inventory = [first, second].map((value, index) => {
      const at = { ...root.at, state: 'mounted' as const, gearId: 'bike', slot: 'personal.clamp' }
      return fakeRow('part', `remote-${index}`, `Remote ${index + 1}`, 'bike.handlebar_remote', {
        at,
        today: at,
        attributes: { 'bike.remote_functions': [value] },
      })
    })
    const { review } = await show({ equipment: [root], inventory })
    click('Create a template from existing equipment')
    set('Equipment or assembly', 'gear:bike')
    const create = screen.getByRole('button', { name: 'Create template from selection' })
    const functions = screen.getAllByRole('checkbox', { name: /^Functions ·/ })
    expect(functions).toHaveLength(2)
    for (const field of functions) fireEvent.click(field)
    if (first !== second) {
      expect(create).toBeDisabled()
      expect(screen.getByText(/one set of defaults for each shared position/)).toBeInTheDocument()
      fireEvent.click(create)
      expect(review).not.toHaveBeenCalled()
      for (const field of functions) fireEvent.click(field)
    }
    expect(create).toBeEnabled()
    fireEvent.click(create)
    click('Review changes')
    expect(review).toHaveBeenCalledOnce()
    const templates: Template[] = review.mock.calls[0][0][0].data.catalog.templates
    expect(templates).toHaveLength(1)
    expect(templates[0].slots).toEqual([
      {
        ...layout.slots[0],
        template: undefined,
        attributeDefaults: first === second ? { 'bike.remote_functions': [first] } : {},
        measurements: [],
        tasks: [],
      },
    ])
  })
  it('keeps the choice of the equipment a template is built from across views', async () => {
    const { unmount } = await show(rows)
    click('Create a template from existing equipment')
    set('Equipment or assembly', 'gear:g')
    expect(
      screen.getByText(/Free positions the template keeps: .*Front wheel.*Chain · instead of Belt/),
    ).toBeInTheDocument()
    unmount()
    render(
      <QueryClientProvider client={new QueryClient()}>
        <CatalogManager revision="r1" onReview={vi.fn()} {...rows} />
      </QueryClientProvider>,
    )
    expect(await screen.findByLabelText('Equipment or assembly')).toHaveValue('gear:g')
  })
})
