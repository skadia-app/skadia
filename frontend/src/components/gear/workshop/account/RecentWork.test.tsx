import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, within } from '@testing-library/react'
import type { ReactNode } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import type { ServiceTask } from '@/api/workshop'
import { row, serviceEvent, workshopResponse, type HomeAccount } from '@/test/workshopHomeFixtures'
import { RecentWork } from './RecentWork'

const server = vi.hoisted(() => ({ account: undefined as unknown as HomeAccount }))
vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient: vi.fn((path: string) => Promise.resolve(workshopResponse(server.account, path))),
}))
vi.mock('@/providers/UserProvider', () => ({ useCurrentUserId: () => 'owner' }))

const task = { id: 'clean', name: 'Clean chain' } as ServiceTask
const trail = row('gear', 'trail', 'Trail bike')
const chain = row('part', 'chain', 'Chain 12', {
  today: { state: 'mounted', gearId: 'trail', free: false, active: true, reminders: true },
  care: { definitions: [task] } as never,
})
const spare = row('part', 'spare', 'Spare tyre', { state: 'stored' })

function wrap(children: ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>
}

beforeEach(async () => {
  await i18n.changeLanguage('en')
  server.account = { activated: true, rows: [trail, chain, spare], notices: [], operations: [] }
})

describe('RecentWork', () => {
  it('lists service work with task, part, equipment and minute-precise time and opens an entry', async () => {
    const onOpen = vi.fn()
    const newest = serviceEvent('e2', '2026-02-01T10:05:42.123456Z', chain.target, { taskIds: ['clean'] })
    const legacy = serviceEvent('e1', '2026-01-01T09:00:00Z', spare.target, { description: 'Patched', legacy: true })
    render(wrap(<RecentWork events={[newest, legacy]} zone="UTC" equipment={[trail]} onOpen={onOpen} />))
    const entries = screen.getAllByRole('listitem')
    // Until the names are read nothing stands in for them.
    expect(entries[0]).not.toHaveTextContent('Service entry')
    expect(within(entries[0]).getByRole('status')).toBeInTheDocument()
    expect(await within(entries[0]).findByText('Clean chain')).toBeInTheDocument()
    expect(await within(entries[0]).findByText('Chain 12 · Trail bike')).toBeInTheDocument()
    expect(entries[0]).toHaveTextContent('Feb 1, 2026, 10:05')
    expect(entries[0]).not.toHaveTextContent('10:05:42')
    expect(entries[1]).toHaveTextContent('Patched')
    expect(await within(entries[1]).findByText('Spare tyre · In storage')).toBeInTheDocument()
    fireEvent.click(within(entries[0]).getByRole('button'))
    expect(onOpen).toHaveBeenCalledWith(newest)
  })

  it('reports loading, failure and an empty log', () => {
    const props = { zone: 'UTC', equipment: [], onOpen: vi.fn() }
    const { rerender } = render(<RecentWork {...props} pending />)
    expect(screen.getByRole('status')).toBeInTheDocument()
    rerender(<RecentWork {...props} failed />)
    expect(screen.getByRole('alert')).toBeInTheDocument()
    rerender(<RecentWork {...props} events={[]} />)
    expect(screen.getByText('No work recorded yet.')).toBeInTheDocument()
  })
})
