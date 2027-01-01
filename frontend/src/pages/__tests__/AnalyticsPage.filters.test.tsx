import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import '@testing-library/jest-dom'
import type { ReactNode } from 'react'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { afterEach, describe, expect, it, vi } from 'vitest'
import FilterNotAppliedBadge from '@/components/analytics/filters/FilterNotAppliedBadge'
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

/** beside stands for what a tab shows below the panel. */
function renderPage(path: string, beside?: ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <GlobalSportSettingsProvider>
        <MemoryRouter initialEntries={[path]}>
          <AnalyticsPage />
          {beside}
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

describe('The note that the filter does not apply', () => {
  afterEach(() => {
    Reflect.deleteProperty(Element.prototype, 'scrollIntoView')
  })

  it('opens the filter panel and brings it into view', () => {
    const inView: string[] = []
    Element.prototype.scrollIntoView = function () {
      inView.push(this.id)
    }
    renderPage('/analytics/health?sport_type=cycling', <FilterNotAppliedBadge />)

    fireEvent.click(screen.getByRole('button', { name: /Filter gilt hier nicht/ }))

    expect(inView).toEqual(['analytics-filter-panel'])
    const panel = document.getElementById('analytics-filter-panel')
    expect(panel).toHaveFocus()
    // It ends below the fixed bar at the top.
    expect(panel).toHaveClass('scroll-mt-16')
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

describe('Saved analytics filters', () => {
  const STORAGE_KEY = 'skadia-analytics-presets'

  afterEach(() => {
    localStorage.clear()
    vi.restoreAllMocks()
  })

  function profileOfDay(today: string, from: string) {
    const fetch = vi.spyOn(globalThis, 'fetch')
    fetch.mockImplementation(async () =>
      Response.json({ account_today: today, date_presets: { '30d': { from, to: today } } }),
    )
  }

  function openPanel(query = '') {
    const view = renderPage(`/analytics/training${query}`)
    fireEvent.click(screen.getByRole('button', { name: /^Filter/ }))
    return view
  }

  /** Waits for the check of the period against the account before saving. */
  async function saveOnceChecked(name: string) {
    fireEvent.click(screen.getByRole('button', { name: '+ Als Filter-Preset speichern' }))
    fireEvent.change(screen.getByPlaceholderText('Filter-Name…'), { target: { value: name } })
    await waitFor(() => expect(screen.getByRole('button', { name: 'Speichern' })).toBeEnabled())
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
  }

  const savedPresets = () => JSON.parse(localStorage.getItem(STORAGE_KEY) ?? '[]')

  async function chooseLast30Days(from: string) {
    fireEvent.click(screen.getByRole('button', { name: '30 Tage' }))
    await waitFor(() => expect(location().params.get('from')).toBe(from))
  }

  it('moves a period of the last days along with the current day', async () => {
    profileOfDay('2026-01-31', '2026-01-02')
    const first = openPanel('?sport_type=cycling')
    await chooseLast30Days('2026-01-02')
    await saveOnceChecked('Month')
    first.unmount()

    vi.restoreAllMocks()
    profileOfDay('2026-03-31', '2026-03-02')
    openPanel()
    fireEvent.click(screen.getByRole('button', { name: 'Month' }))

    await waitFor(() => expect(location().params.get('from')).toBe('2026-03-02'))
    expect(location().params.get('to')).toBe('2026-03-31')
    expect(location().params.get('sport_type')).toBe('cycling')
  })

  it('keeps the period relative across tabs and says so before saving', async () => {
    profileOfDay('2026-01-31', '2026-01-02')
    openPanel()
    await chooseLast30Days('2026-01-02')
    fireEvent.click(screen.getByRole('link', { name: 'Statistiken' }))

    fireEvent.click(screen.getByRole('button', { name: '+ Als Filter-Preset speichern' }))

    expect(
      await screen.findByText('Der Zeitraum wird als „30 Tage“ gespeichert, nicht als feste Tage.'),
    ).toBeInTheDocument()
  })

  it.each([
    ['typed by hand', () => fireEvent.change(screen.getByLabelText('Von'), { target: { value: '2026-01-10' } })],
    ['reset', () => fireEvent.click(screen.getAllByRole('button', { name: 'Zurücksetzen' })[0])],
  ])('saves fixed days once the dates were %s', async (_how, change) => {
    profileOfDay('2026-01-31', '2026-01-02')
    openPanel()
    await chooseLast30Days('2026-01-02')
    change()
    await saveOnceChecked('Fixed')

    const [saved] = savedPresets()
    expect(saved.period).toBeUndefined()
    expect(saved.filters.from).toBe(location().params.get('from') ?? '')
  })

  it.each([
    ['other dates', '?period=30d&from=2020-01-01&to=2020-12-31'],
    ['the dates of an earlier day', '?period=30d&from=2026-01-01&to=2026-01-30'],
    ['no end', '?period=30d&from=2026-01-02'],
    ['no dates', '?period=30d'],
  ])('saves fixed days when a link names a period with %s', async (_case, query) => {
    profileOfDay('2026-01-31', '2026-01-02')
    openPanel(query)

    await saveOnceChecked('Fixed')

    const [saved] = savedPresets()
    expect(saved.period).toBeUndefined()
    expect(saved.filters.from).toBe(location().params.get('from') ?? '')
    expect(screen.queryByText(/nicht als feste Tage/)).not.toBeInTheDocument()
  })

  it('skips entries of the storage that are no filter', () => {
    localStorage.setItem(
      STORAGE_KEY,
      JSON.stringify([null, 'text', { name: 'x' }, { filters: {} }, { name: 'Tour', filters: { from: '2025-06-01' } }]),
    )
    openPanel()

    expect(screen.getAllByRole('button', { name: 'Preset löschen' })).toHaveLength(1)
    fireEvent.click(screen.getByRole('button', { name: 'Tour' }))
    expect(location().params.get('from')).toBe('2025-06-01')
  })

  it('shows the filters when the storage takes no writes', () => {
    localStorage.setItem(STORAGE_KEY, JSON.stringify([{ name: 'Tour', filters: {} }]))
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new DOMException('full', 'QuotaExceededError')
    })

    openPanel()

    expect(screen.getByRole('button', { name: 'Tour' })).toBeInTheDocument()
  })

  it('loads fixed filters of earlier versions and deletes only the chosen one', () => {
    localStorage.setItem(
      STORAGE_KEY,
      JSON.stringify([
        { name: 'Tour', filters: { from: '2025-06-01', to: '2025-06-30' } },
        { name: 'Tour', filters: { from: '2024-06-01', to: '2024-06-30' } },
      ]),
    )
    openPanel()

    fireEvent.click(screen.getAllByRole('button', { name: 'Preset löschen' })[0])
    fireEvent.click(screen.getByRole('button', { name: 'Tour' }))

    expect(location().params.get('from')).toBe('2024-06-01')
    expect(location().params.get('to')).toBe('2024-06-30')
  })
})
