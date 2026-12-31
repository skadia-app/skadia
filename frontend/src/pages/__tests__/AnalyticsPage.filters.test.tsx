import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen } from '@testing-library/react'
import '@testing-library/jest-dom'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import { GlobalSportSettingsProvider } from '@/lib/globalSportSettings'
import AnalyticsPage from '../AnalyticsPage'

vi.mock('@/api/stats', () => ({ fetchSportTypeStats: vi.fn(async () => []) }))
vi.mock('@/api/tags', () => ({
  fetchTags: vi.fn(async () => [
    { id: 'tag-a', name: 'Alpine', color: '#111111' },
    { id: 'tag-b', name: 'Commute', color: '#222222' },
  ]),
}))
vi.mock('@/api/gear', () => ({
  fetchGear: vi.fn(async () => [
    { id: 'gear-a', name: 'Blue bike', type: 'bike', is_retired: false },
    { id: 'gear-b', name: 'Old shoes', type: 'shoes', is_retired: true },
  ]),
}))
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

/** The chips below the tabs that name the active filters. */
function summary() {
  return screen.getByRole('list', { name: 'Aktiv:' })
}

describe('Analytics filter summary', () => {
  it('names a country that a chart click filtered', () => {
    renderPage('/analytics/stats?country=AT')
    expect(summary()).toHaveTextContent('Österreich')
  })

  it.each([
    ['from=2025-01-01', '2025-01-01'],
    ['sport_type=running%3Atrail', 'Laufen: Trail'],
    ['sport_type=running%3Atrail%2Ccycling%3Aroad', '2 Sportarten'],
    ['is_commute=true', 'Pendeln'],
    ['is_race=false', 'Wettkampf: Ohne'],
    ['is_electric=false', 'E-Antrieb: Ohne'],
    ['is_indoor=true', 'Indoor: Nur'],
    ['is_virtual=true', 'Virtuell: Nur'],
    ['dist_min=10&dist_max=50', 'Distanz (km): 10–50'],
    ['elev_min=500', 'Höhenmeter (m): ≥ 500'],
    ['hr_max=150', 'Herzfrequenz (bpm): ≤ 150'],
    ['power_min=200', 'Leistung (W): ≥ 200'],
    ['pace_max=360', 'Tempo (s/km): ≤ 360'],
    ['season=winter%2Cfruehling', 'Winter, Frühling'],
    ['weekday=1%2C0', 'Mo, So'],
    ['tags=alpine', 'alpine'],
  ])('names %s', (query, chip) => {
    renderPage(`/analytics/training?${query}`)
    expect(summary()).toHaveTextContent(chip)
  })

  it.each([
    ['include_tags=tag-a', 'Alpine'],
    ['exclude_tags=tag-b', 'Ohne Commute'],
    ['gear_id=gear-a', 'Blue bike'],
    ['include_gear=gear-a', 'Blue bike'],
    ['exclude_gear=gear-b', 'Ohne Old shoes'],
    ['include_tags=gone', 'Unbekannter Tag'],
    ['include_gear=gone', 'Unbekannte Ausrüstung'],
  ])('names %s by name', async (query, chip) => {
    renderPage(`/analytics/training?${query}`)
    expect(await screen.findByText(chip)).toBeInTheDocument()
    expect(summary()).toHaveTextContent(chip)
  })

  it('is absent without a filter', () => {
    renderPage('/analytics/training')
    expect(screen.queryByRole('list', { name: 'Aktiv:' })).not.toBeInTheDocument()
  })
})

describe('Analytics filter reset', () => {
  function openPanel(query: string) {
    renderPage(`/analytics/training?${query}`)
    fireEvent.click(screen.getByRole('button', { name: /^Filter/ }))
  }

  it('does not bring back the old tags with the next click', async () => {
    openPanel('include_tags=tag-a')

    fireEvent.click(screen.getAllByRole('button', { name: 'Zurücksetzen' })[0])
    fireEvent.focus(screen.getByPlaceholderText('Tags filtern...'))
    fireEvent.click(await screen.findByRole('button', { name: /Commute/ }))

    expect(location().params.get('include_tags')).toBe('tag-b')
  })

  it('does not bring back the old gear with the next click', async () => {
    openPanel('include_gear=gear-c&exclude_gear=gear-d')

    fireEvent.click(screen.getAllByRole('button', { name: 'Zurücksetzen' })[0])
    fireEvent.focus(screen.getByPlaceholderText('Ausrüstung suchen...'))
    fireEvent.click(await screen.findByRole('button', { name: /Blue bike/ }))

    expect(location().params.get('include_gear')).toBe('gear-a')
    expect(location().params.get('exclude_gear')).toBeNull()
  })
})
