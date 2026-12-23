import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { WorkshopRow } from '@/api/workshop'
import { i18n } from '@/i18n/i18n'
import { gearSchema } from '@/lib/generatedGearSchema'
import { apiFetch } from '@/lib/auth'
import { fakeRow } from '@/test/workshopFakeServer'
import { CatalogManager } from './CatalogManager'
import { mergeDraft } from './model'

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
  vi.mocked(apiFetch).mockImplementation(async () => Response.json(schema, { headers: { ETag: '"catalog"' } }))
})
async function show(rows: { equipment?: WorkshopRow[]; inventory?: WorkshopRow[] } = {}) {
  const apply = vi.fn()
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <CatalogManager revision="r1" onApply={apply} {...rows} />
    </QueryClientProvider>,
  )
  await screen.findByRole('searchbox')
  return { apply }
}
const click = (name: string) => fireEvent.click(screen.getByRole('button', { name }))
const set = (name: string, value: string) => fireEvent.change(screen.getByLabelText(name), { target: { value } })
describe('Personal catalog', () => {
  it('passes saved templates to application', async () => {
    const { apply } = await show()
    fireEvent.click(screen.getAllByRole('button', { name: 'Use template' })[0])
    expect(apply).toHaveBeenCalledWith(bike)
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
    const found = () => screen.queryAllByText(/^Used in:/).map(line => line.closest('li')!.textContent)
    search('Rear sprockets')
    expect(found()).toEqual([expect.stringMatching(/^Cassette/)])
    search('Front tire')
    expect(found()).toEqual([expect.stringMatching(/^Tire/)])
    search('Brakes')
    expect(found()).toContainEqual(expect.stringMatching(/^Brake hose/))
    search('')
    set('Wear and consumables', 'consumable')
    expect(found()).toEqual([expect.stringMatching(/^Tubeless sealant/)])
    set('Wear and consumables', 'wear')
    expect(found()).toContainEqual(expect.stringMatching(/^Chain/))
    expect(found()).not.toContainEqual(expect.stringMatching(/^Fork/))
  })
})

describe('Explanations of the entries', () => {
  const rows = {
    equipment: [fakeRow('gear', 'g', 'Tourer', 'bike')],
    inventory: [
      fakeRow('part', 'a', 'Chain A', 'bike.chain', { attributes: { 'personal.finish': 'nickel' } }),
      fakeRow('part', 'b', 'Saddle B', 'bike.saddle'),
    ],
  }
  it('says where an entry is used and which parts a change affects', async () => {
    await show(rows)
    click('Part types')
    expect(screen.getByText(/Fields and default values apply to new parts/)).toBeInTheDocument()
    fireEvent.change(screen.getByRole('searchbox'), { target: { value: 'Chain' } })
    const chain = screen.getByText('Chain').closest('li')!
    expect(chain).toHaveTextContent(/Used in: 1 part · template/)
  })
  it('shows the kind of a field with an example value', async () => {
    await show(rows)
    click('Fields')
    expect(screen.getByText('Finish').closest('li')).toHaveTextContent('Text · for example nickel')
  })
})
