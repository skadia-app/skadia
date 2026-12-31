import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen } from '@testing-library/react'
import '@testing-library/jest-dom'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import { GlobalSportSettingsProvider } from '@/lib/globalSportSettings'
import AnalyticsPage from '../AnalyticsPage'

vi.mock('@/api/stats', () => ({ fetchSportTypeStats: vi.fn(async () => []) }))
vi.mock('@/api/tags', () => ({ fetchTags: vi.fn(async () => []) }))
vi.mock('@/api/gear', () => ({ fetchGear: vi.fn(async () => []) }))
vi.mock('@/hooks/useCapabilities', () => ({ useCapabilities: () => ({ data: undefined }) }))

function CurrentLocation() {
  const { pathname, search } = useLocation()
  return <output data-testid="location">{pathname + search}</output>
}

function renderPage(path: string) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <GlobalSportSettingsProvider>
        <MemoryRouter initialEntries={[path]}>
          <AnalyticsPage />
          <CurrentLocation />
        </MemoryRouter>
      </GlobalSportSettingsProvider>
    </QueryClientProvider>,
  )
}

function location() {
  const url = new URL(screen.getByTestId('location').textContent ?? '', 'http://test')
  return { path: url.pathname, params: url.searchParams }
}

describe('Analytics tabs', () => {
  it('keep the filter from tab to tab', () => {
    renderPage('/analytics/training?from=2025-01-01&sport_type=cycling&is_indoor=false')

    for (const [tab, path] of [
      ['Statistiken', '/analytics/stats'],
      ['Bestleistungen', '/analytics/records'],
      ['Gesundheit', '/analytics/health'],
    ]) {
      fireEvent.click(screen.getByRole('link', { name: tab }))
      expect(location().path).toBe(path)
      expect(location().params.toString()).toBe('from=2025-01-01&sport_type=cycling&is_indoor=false')
    }
  })

  it('leave behind what belongs to one tab only', () => {
    renderPage('/analytics/records?sport=cycling&tab=power&sport_type=running')

    fireEvent.click(screen.getByRole('link', { name: 'Statistiken' }))

    expect(location().params.toString()).toBe('sport_type=running')
  })
})
