import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render as renderTree, screen, within } from '@testing-library/react'
import type { ReactElement } from 'react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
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

function render(tree: ReactElement) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return renderTree(<QueryClientProvider client={client}>{tree}</QueryClientProvider>)
}

beforeEach(async () => {
  await i18n.changeLanguage('en')
})

describe('EquipmentList', () => {
  it('shows one line per equipment with its notice and unclear state', () => {
    const openNotice = vi.fn()
    render(
      <MemoryRouter>
        <EquipmentList
          rows={[
            row('gear', 'trail', 'Trail bike', {
              notices: {
                counts: noticeCounts({ open: 1, tasks: 1, all: 1, dueSoon: 1 }),
                matches: 1,
                first: notice('n1', 'Clean chain', { state: 'dueSoon' }),
                rows: null,
              },
            }),
            row('gear', 'skis', 'Touring skis', {
              notices: { counts: noticeCounts({ unclear: 2, all: 2 }), matches: 0, rows: null },
            }),
          ]}
          links={{ url: (id?: string) => `/gear/${id}`, openNotice, openAll: vi.fn() }}
        />
      </MemoryRouter>,
    )
    const lines = screen.getAllByRole('listitem')
    expect(within(lines[0]).getByRole('link')).toHaveAttribute('href', '/gear/trail')
    expect(within(lines[0]).getByText('1 due soon')).toBeInTheDocument()
    expect(within(lines[0]).queryByRole('button', { name: /All/ })).not.toBeInTheDocument()
    fireEvent.click(within(lines[0]).getByRole('button', { name: 'View' }))
    expect(openNotice).toHaveBeenCalledWith(expect.objectContaining({ id: 'n1' }))
    expect(within(lines[1]).getByText('2 to clarify')).toBeInTheDocument()
    expect(within(lines[1]).getByRole('button', { name: 'Show all 2 tasks' })).toBeInTheDocument()
  })

  it('says how long ago an ageing consumable was bought', () => {
    vi.useFakeTimers({ toFake: ['Date'] })
    vi.setSystemTime(new Date('2026-12-19T12:00:00Z'))
    try {
      render(
        <MemoryRouter>
          <EquipmentList
            rows={[
              row('gear', 'sealant', 'Sealant bottle', { age: { since: '2026-08-10', basis: 'purchase' } }),
              row('gear', 'trail', 'Trail bike'),
            ]}
            links={{ url: (id?: string) => `/gear/${id}`, openNotice: vi.fn(), openAll: vi.fn() }}
            zone="UTC"
          />
        </MemoryRouter>,
      )
      const lines = screen.getAllByRole('listitem')
      expect(within(lines[0]).getByText(/bought 4 months ago/)).toBeInTheDocument()
      expect(within(lines[1]).queryByText(/bought/)).not.toBeInTheDocument()
    } finally {
      vi.useRealTimers()
    }
  })
})
