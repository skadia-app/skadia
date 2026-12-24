import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render as renderTree, screen, within } from '@testing-library/react'
import type { ReactElement } from 'react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { EquipmentCards } from './EquipmentCards'
import { EquipmentList } from './EquipmentList'
import { noticeCounts } from '@/test/noticeCounts'
import { notice, row } from '@/test/workshopHomeFixtures'

vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient: vi.fn(() => Promise.reject(new Error('offline'))),
}))
vi.mock('@/providers/UserProvider', () => ({
  useCurrentUserId: () => 'owner',
  useUser: () => ({ locale: 'en', units: 'metric' }),
}))

const counts = noticeCounts({ open: 3, tasks: 3, parts: 1, all: 3, due: 2, dueSoon: 1 })
const rows = [
  row('gear', 'trail', 'Trail bike', {
    notices: { counts, matches: 3, first: notice('n1', 'Inspect tyre'), rows: null },
  }),
  row('gear', 'gravel', 'Gravel bike', {
    state: 'stored',
    notices: { counts: noticeCounts({ all: 1, current: 1 }), matches: 0, rows: null },
  }),
  row('gear', 'skis', 'Touring skis', {
    scope: 'winter',
    typeKey: 'ski',
    totals: { distance_m: { value: 1000 }, activity_count: { value: 12 } } as never,
  }),
]

function links() {
  return { url: vi.fn((id?: string) => `/gear/${id}`), openNotice: vi.fn(), openAll: vi.fn() }
}

function render(tree: ReactElement) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return renderTree(<QueryClientProvider client={client}>{tree}</QueryClientProvider>)
}

beforeEach(async () => {
  await i18n.changeLanguage('en')
})

describe('EquipmentCards', () => {
  it('shows name, usage and a state chip, but leaves the notices to the open maintenance list', () => {
    const link = links()
    render(
      <MemoryRouter>
        <EquipmentCards rows={rows} links={link} />
      </MemoryRouter>,
    )
    const cards = screen.getAllByRole('listitem')
    expect(cards.map(card => within(card).getByRole('heading').textContent)).toEqual([
      'Trail bike',
      'Gravel bike',
      'Touring skis',
    ])
    expect(within(cards[0]).getByText('2 due now')).toBeInTheDocument()
    expect(within(cards[0]).getByRole('link')).toHaveAttribute('href', '/gear/trail')
    expect(within(cards[1]).getByText('On schedule')).toBeInTheDocument()
    expect(within(cards[1]).getByText(/Stored/)).toBeInTheDocument()

    expect(within(cards[0]).queryByText('Inspect tyre')).toBeNull()
    expect(within(cards[0]).queryByRole('button')).toBeNull()
  })

  it.each([
    ['cards', EquipmentCards],
    ['list', EquipmentList],
  ])('names a wrong or unknown type and leads to its correction in the %s', (_, View) => {
    const url = vi.fn((id?: string, changes?: Record<string, string | null>) =>
      id ? `/gear/${id}` : `/gear?tab=${changes?.tab}`,
    )
    render(
      <MemoryRouter>
        <View
          rows={[
            row('gear', 'chain', 'Spare chain', { typeKey: 'bike.chain', classification: 'componentOnly' }),
            row('gear', 'old', 'Old bike', { typeKey: 'bike.imaginary', classification: 'unknown' }),
            row('gear', 'trail', 'Trail bike'),
            row('gear', 'open', 'Open import', {
              typeKey: 'bike.imaginary',
              classification: 'unknown',
              review: 'pending_review',
            }),
          ]}
          links={{ ...links(), url }}
        />
      </MemoryRouter>,
    )
    const [chain, old, trail, open] = screen.getAllByRole('listitem')
    expect(within(chain).getByText(/^Chain/)).toBeInTheDocument()
    expect(within(old).getByText(/^Unknown type/)).toBeInTheDocument()
    expect(screen.queryByText(/bike\./)).toBeNull()
    expect(within(chain).getByRole('link', { name: 'Check type: Spare chain' })).toHaveAttribute(
      'href',
      '/gear?tab=review',
    )
    expect(within(old).getByRole('link', { name: 'Check type: Old bike' })).toBeInTheDocument()
    expect(within(trail).queryByText('Check type')).toBeNull()
    // The page for corrections lists only confirmed equipment.
    expect(within(open).queryByText('Check type')).toBeNull()
  })

  it.each([
    ['cards', EquipmentCards],
    ['list', EquipmentList],
  ])('claims no schedule for equipment without any task in the %s', (_, View) => {
    const untouched = { counts: noticeCounts(), matches: 0, rows: null }
    render(
      <MemoryRouter>
        <View rows={[row('gear', 'trail', 'Trail bike', { notices: untouched })]} links={links()} />
      </MemoryRouter>,
    )
    expect(screen.getByText('Trail bike')).toBeInTheDocument()
    expect(screen.queryByText('On schedule')).toBeNull()
  })

  it.each([
    ['cards', EquipmentCards],
    ['list', EquipmentList],
  ])('keeps due and unclear maintenance apart and names the opening balance in the %s', (_, View) => {
    const opening = { target: { kind: 'gear', id: 'trail' }, at: '2025-04-01T10:00:00Z', value: 1200000 }
    render(
      <MemoryRouter>
        <View
          rows={[
            row('gear', 'trail', 'Trail bike', {
              totals: { distance_m: { value: 4200000, opening }, activity_count: { value: 5 } } as never,
              notices: { counts: noticeCounts({ due: 1, dueSoon: 2, unclear: 3, all: 6 }), matches: 6, rows: null },
            }),
          ]}
          links={links()}
          zone="UTC"
        />
      </MemoryRouter>,
    )
    const item = screen.getAllByRole('listitem')[0]
    for (const chip of ['1 due now', '2 due soon', '3 to clarify'])
      expect(within(item).getByText(chip)).toBeInTheDocument()
    expect(within(item).getByText(/Opening balance 1,200\.0 km on/)).toBeInTheDocument()
  })

  it('names the activities after the scope in cards and list', () => {
    const { unmount } = render(
      <MemoryRouter>
        <EquipmentCards rows={rows} links={links()} />
      </MemoryRouter>,
    )
    expect(screen.getByText(/12 tours/)).toBeInTheDocument()
    unmount()
    render(
      <MemoryRouter>
        <EquipmentList rows={rows} links={links()} />
      </MemoryRouter>,
    )
    expect(screen.getByText(/12 tours/)).toBeInTheDocument()
  })

  it('leads with the days of use where nothing measures a distance and marks ascent and descent', () => {
    const facts = [
      row('gear', 'runner', 'Trail shoes', {
        scope: 'shoes',
        typeKey: 'shoes',
        totals: { distance_m: { value: 76000 }, activity_count: { value: 6 } } as never,
      }),
      row('gear', 'touring', 'Touring skis', {
        scope: 'winter',
        typeKey: 'ski',
        totals: {
          elevation_gain_m: { value: 3750 },
          elevation_loss_m: { value: 3700 },
          activity_count: { value: 3 },
          use_days: { value: 2 },
        } as never,
      }),
      row('gear', 'rope', 'Half rope', {
        scope: 'climb',
        typeKey: 'climb.rope',
        totals: { activity_count: { value: 14 }, use_days: { value: 12, minimum: 11, certainty: 'minimum' } } as never,
      }),
    ]
    render(
      <MemoryRouter>
        <EquipmentCards rows={facts} links={links()} />
      </MemoryRouter>,
    )
    const cards = screen.getAllByRole('listitem')
    expect(within(cards[0]).getByText('76.0 km · 6 runs')).toBeInTheDocument()
    expect(within(cards[1]).getByText('2 days of use · ↑ 3,750 m · ↓ 3,700 m · 3 tours')).toBeInTheDocument()
    expect(within(cards[2]).getByText('≥ 11 days of use · 14 activities')).toBeInTheDocument()
  })

  it('lists the same matches in the same order as the list layout', () => {
    const { unmount } = render(
      <MemoryRouter>
        <EquipmentCards rows={rows} links={links()} />
      </MemoryRouter>,
    )
    const cards = screen.getAllByRole('link').map(link => link.getAttribute('href'))
    unmount()
    render(
      <MemoryRouter>
        <EquipmentList rows={rows} links={links()} />
      </MemoryRouter>,
    )
    expect(screen.getAllByRole('link').map(link => link.getAttribute('href'))).toEqual(cards)
  })

  it('shows a picture when one is given and the type pictogram otherwise', () => {
    render(
      <MemoryRouter>
        <EquipmentCards
          rows={rows}
          links={links()}
          renderImage={item => (item.target.id === 'trail' ? <img alt="Trail bike" /> : undefined)}
        />
      </MemoryRouter>,
    )
    expect(screen.getAllByRole('img')).toHaveLength(1)
  })
})
