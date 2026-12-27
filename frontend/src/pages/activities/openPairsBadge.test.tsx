import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { apiClient } from '@/api/client'
import { i18n } from '@/i18n/i18n'
import { ActivityListHeader } from './ActivityListControls'
import { useActivitiesListing } from './useActivitiesListing'

vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient: vi.fn(),
}))

function Header() {
  return <ActivityListHeader listing={useActivitiesListing(() => {}, undefined)} />
}

const queueRequests = () =>
  vi
    .mocked(apiClient)
    .mock.calls.map(([path]) => path)
    .filter(path => path.startsWith('/fusion-queue'))

async function renderHeader(openCases: number) {
  vi.mocked(apiClient).mockImplementation(async path => {
    if (path.startsWith('/fusion-queue')) return { cases: [], total: openCases, computing: false }
    if (path.startsWith('/activities?')) return { activities: [], next_cursor: null, total: 0 }
    return []
  })
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter>
        <Header />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  await waitFor(() => expect(queryClient.getQueryData(['recording-groups-badge'])).toMatchObject({ total: openCases }))
}

const label = (count: number, displayCount: string) =>
  i18n.t('activities.page.fusionCandidates', { count, displayCount })
const badge = () => document.querySelector('a[href="/workshop/fusion"]')

describe('badge of open cases in the activity list', () => {
  beforeEach(() => vi.clearAllMocks())

  it.each([1, 24, 99])('counts %i open cases', async count => {
    await renderHeader(count)
    expect(await screen.findByText(label(count, String(count)))).toBeInTheDocument()
  })

  it('waits for the upload debounce instead of starting a comparison at once', async () => {
    await renderHeader(1)
    expect(queueRequests()).toEqual(['/fusion-queue/cases?limit=0&trigger=debounced'])
  })

  it('is missing without open cases', async () => {
    await renderHeader(0)
    expect(badge()).toBeNull()
  })

  it('shows the exact total and explains the open cases above 100', async () => {
    await renderHeader(145)
    expect(badge()).toHaveAttribute('title', i18n.t('recordingCards.tooltip', { count: 145 }))
    expect(await screen.findByText(label(145, '145'))).toBeInTheDocument()
  })
})
