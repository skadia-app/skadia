import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { WorkshopRow } from '@/api/workshop'
import { i18n } from '@/i18n/i18n'
import type { PersonalCatalog } from '@/lib/gearSchema'
import { gearSchema } from '@/lib/generatedGearSchema'
import { fakeRow } from '@/test/workshopFakeServer'
import { CatalogImpact } from './CatalogImpact'
import { catalogChange, mergeDraft } from './model'

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ units: 'metric', locale: 'en' }) }))
vi.mock('@/lib/auth', () => ({ apiFetch: vi.fn(), isAuthenticated: () => false }))

beforeEach(async () => {
  await i18n.changeLanguage('en')
})

const task = (km: number) => ({
  key: 'personal.wax',
  labels: { de: 'Wax' },
  conditions: [{ metric: 'distance_m', limit: km * 1000 }],
})
const type = (extra: object) => ({ key: 'personal.x', labelDe: 'Race chain', parentKey: 'bike.chain', ...extra })
const saved: PersonalCatalog = {
  attributes: [{ key: 'personal.f', labelDe: 'Coating', valueType: 'string' }],
  componentTypes: [type({ workshop: { tasks: [task(300)] } })],
}

function show(draft: PersonalCatalog, rows: WorkshopRow[] = []) {
  const client = new QueryClient()
  client.setQueryData(['gear-schema', 0], { schema: mergeDraft(gearSchema, saved), etag: 'w1' })
  render(
    <QueryClientProvider client={client}>
      <CatalogImpact changes={[catalogChange(draft)]} rows={rows} />
    </QueryClientProvider>,
  )
  return screen.queryAllByRole('article')
}
const lines = (entry: HTMLElement) =>
  within(entry)
    .getAllByRole('row')
    .slice(1)
    .map(row => [...row.children].map(cell => cell.textContent))

describe('comparison of a catalog change', () => {
  it('shows changed fields, defaults and rules side by side with the use of the entry', () => {
    const entries = show(
      {
        ...saved,
        componentTypes: [type({ attributeKeys: ['personal.f'], workshop: { tasks: [task(400)] } })],
        componentOverrides: { 'personal.x': { attributeDefaults: { 'personal.f': 'nickel' } } },
      },
      [fakeRow('part', 'a', 'Chain A', 'personal.x'), fakeRow('part', 'b', 'Chain B', 'bike.chain')],
    )
    expect(entries).toHaveLength(1)
    expect(within(entries[0]).getByRole('heading')).toHaveTextContent('Race chain changed')
    expect(lines(entries[0])).toEqual([
      ['Fields', '–', 'Coating'],
      ['Default value · Coating', '–', 'nickel'],
      ['Maintenance rule · Wax', expect.stringContaining('300.0 km'), expect.stringContaining('400.0 km')],
    ])
    expect(entries[0]).toHaveTextContent('Used in: 1 part')
  })

  it('names new and removed entries and leaves equal ones out', () => {
    const entries = show({
      ...saved,
      componentTypes: [],
      attributes: [...saved.attributes!, { key: 'personal.g', labelDe: 'Finish', valueType: 'number' }],
    })
    expect(entries.map(entry => within(entry).getByRole('heading').textContent)).toEqual([
      'Race chain will be removed',
      'Finish new',
    ])
    expect(lines(entries[1])).toEqual([['Field type', 'Number']])
  })

  it('says when nothing differs', () => {
    expect(show(structuredClone(saved))).toEqual([])
    expect(screen.getByText('There are no differences from the saved catalog.')).toBeInTheDocument()
  })
})
