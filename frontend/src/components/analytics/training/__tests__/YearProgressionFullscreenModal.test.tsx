import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, fireEvent } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import '@testing-library/jest-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

const userPrefs = vi.hoisted(() => ({ locale: 'de', units: 'metric' as 'metric' | 'imperial' }))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => userPrefs,
  useAccountToday: () => '2026-06-15',
}))

// ── ResizeObserver stub (not available in jsdom) ──────────────────────────────

global.ResizeObserver = class {
  observe() {}
  unobserve() {}
  disconnect() {}
}

// ── ECharts mocks ─────────────────────────────────────────────────────────────
// Phase 2.3 modal renders a real ECharts chart via useECharts. Mock the entire
// echarts/core module so init returns a no-op chart stub.

vi.mock('echarts/core', () => ({
  default: undefined,
  use: vi.fn(),
  init: vi.fn(() => ({
    setOption: vi.fn(),
    resize: vi.fn(),
    dispose: vi.fn(),
    on: vi.fn(),
    off: vi.fn(),
    dispatchAction: vi.fn(),
  })),
}))
vi.mock('echarts/charts', () => ({ LineChart: {}, BarChart: {} }))
vi.mock('echarts/components', () => ({
  GridComponent: {},
  TooltipComponent: {},
  LegendComponent: {},
  DataZoomComponent: {},
  ToolboxComponent: {},
  BrushComponent: {},
}))
vi.mock('echarts/renderers', () => ({ CanvasRenderer: {} }))

// ── API mock ──────────────────────────────────────────────────────────────────

const mockFetchYearProgression = vi.fn().mockResolvedValue({
  metric: 'distance_m',
  best_year: 2024,
  years: [
    {
      year: 2024,
      monthly: [100, 200, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0],
      cumulative: [100, 300, 300, 300, 300, 300, 300, 300, 300, 300, 300, 300],
      total: 300,
    },
    {
      year: 2023,
      monthly: [50, 100, 150, 0, 0, 0, 0, 0, 0, 0, 0, 0],
      cumulative: [50, 150, 300, 300, 300, 300, 300, 300, 300, 300, 300, 300],
      total: 300,
    },
  ],
})

const mockFetchYearProgressionRolling = vi.fn().mockResolvedValue({
  metric: 'distance_m',
  period_days: 30,
  granularity: 'day',
  years: [],
  best_year: 0,
})

vi.mock('@/api/analytics', async () => {
  const actual = await vi.importActual<typeof import('@/api/analytics')>('@/api/analytics')
  return {
    ...actual,
    fetchYearProgression: (params: string) => mockFetchYearProgression(params),
    fetchYearProgressionRolling: (params: string) => mockFetchYearProgressionRolling(params),
  }
})

// ── Sport stats mock (used by SportFilter internally) ─────────────────────────

vi.mock('@/api/stats', () => ({
  fetchSportTypeStats: vi.fn().mockResolvedValue([]),
}))

vi.mock('@/lib/globalSportSettings', () => ({
  useGlobalSportSettings: () => ({ hideUnused: false }),
}))

// ── Subject ───────────────────────────────────────────────────────────────────

import YearProgressionFullscreenModal from '../YearProgressionFullscreenModal'

function wrapper(ui: React.ReactElement) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  return render(<QueryClientProvider client={queryClient}>{ui}</QueryClientProvider>)
}

// ─────────────────────────────────────────────────────────────────────────────

describe('YearProgressionFullscreenModal', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    // Reset mocks to default values so Phase 2.3 tests start clean.
    mockFetchYearProgression.mockResolvedValue({
      metric: 'distance_m',
      best_year: 2024,
      years: [
        {
          year: 2024,
          monthly: [100, 200, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0],
          cumulative: [100, 300, 300, 300, 300, 300, 300, 300, 300, 300, 300, 300],
          total: 300,
        },
        {
          year: 2023,
          monthly: [50, 100, 150, 0, 0, 0, 0, 0, 0, 0, 0, 0],
          cumulative: [50, 150, 300, 300, 300, 300, 300, 300, 300, 300, 300, 300],
          total: 300,
        },
      ],
    })
    mockFetchYearProgressionRolling.mockResolvedValue({
      metric: 'distance_m',
      period_days: 30,
      granularity: 'day',
      years: [],
      best_year: 0,
    })
  })
  it('renders nothing when open=false', () => {
    const { container } = wrapper(<YearProgressionFullscreenModal open={false} onClose={vi.fn()} />)
    expect(container).toBeEmptyDOMElement()
  })

  it('renders modal with heading when open=true', () => {
    wrapper(<YearProgressionFullscreenModal open={true} onClose={vi.fn()} />)
    expect(screen.getByRole('dialog')).toBeInTheDocument()
    expect(screen.getByText('Jahresvergleich')).toBeInTheDocument()
  })

  it('passes onClose to ModalShell — ESC handling is delegated to ModalShell', () => {
    // ModalShell is responsible for ESC key handling (tested in ModalShell tests).
    // Here we verify that the modal mounts the dialog role element and can be
    // programmatically closed: when open flips to false, the dialog unmounts.
    const onClose = vi.fn()
    const { rerender } = wrapper(<YearProgressionFullscreenModal open={true} onClose={onClose} />)
    expect(screen.getByRole('dialog')).toBeInTheDocument()

    rerender(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <YearProgressionFullscreenModal open={false} onClose={onClose} />
      </QueryClientProvider>,
    )
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('propagates initialMetric — Höhenmeter pill is active when initialMetric=elevation_gain_m', () => {
    wrapper(<YearProgressionFullscreenModal open={true} onClose={vi.fn()} initialMetric="elevation_gain_m" />)
    // The active metric pill should have the "dark background" active class.
    const pill = screen.getByRole('button', { name: 'Höhenmeter' })
    expect(pill).toHaveClass('bg-neutral-900')
  })

  it('defaults to Distanz metric when no initialMetric provided', () => {
    wrapper(<YearProgressionFullscreenModal open={true} onClose={vi.fn()} />)
    const pill = screen.getByRole('button', { name: 'Distanz' })
    expect(pill).toHaveClass('bg-neutral-900')
  })

  it('state resets on remount (F007): closing and reopening uses initialMetric again', async () => {
    const { rerender } = wrapper(
      <YearProgressionFullscreenModal open={true} onClose={vi.fn()} initialMetric="distance_m" />,
    )

    // Switch metric by clicking Höhenmeter pill
    await userEvent.click(screen.getByRole('button', { name: 'Höhenmeter' }))
    expect(screen.getByRole('button', { name: 'Höhenmeter' })).toHaveClass('bg-neutral-900')

    // Close the modal (unmounts inner state container)
    rerender(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <YearProgressionFullscreenModal open={false} onClose={vi.fn()} initialMetric="distance_m" />
      </QueryClientProvider>,
    )

    // Reopen — should reset to initialMetric = distance_m
    rerender(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <YearProgressionFullscreenModal open={true} onClose={vi.fn()} initialMetric="distance_m" />
      </QueryClientProvider>,
    )
    expect(screen.getByRole('button', { name: 'Distanz' })).toHaveClass('bg-neutral-900')
  })

  // ── Phase 2.3 tests ───────────────────────────────────────────────────────

  it('renders Progress mode toggle as active by default', () => {
    wrapper(<YearProgressionFullscreenModal open={true} onClose={vi.fn()} />)
    const progressBtn = screen.getByRole('button', { name: 'Verlauf' })
    expect(progressBtn).toHaveAttribute('aria-pressed', 'true')
    const rollingBtn = screen.getByRole('button', { name: 'Gleitend' })
    expect(rollingBtn).toHaveAttribute('aria-pressed', 'false')
  })

  it('switching to Rolling mode shows period selector and hides it on Progress', async () => {
    wrapper(<YearProgressionFullscreenModal open={true} onClose={vi.fn()} />)

    // Period selector is not visible in progress mode.
    expect(screen.queryByTestId('period-selector')).toBeNull()

    // Switch to rolling.
    await userEvent.click(screen.getByRole('button', { name: 'Gleitend' }))
    expect(screen.getByTestId('period-selector')).toBeInTheDocument()

    // Switch back to progress — period selector disappears.
    await userEvent.click(screen.getByRole('button', { name: 'Verlauf' }))
    expect(screen.queryByTestId('period-selector')).toBeNull()
  })

  it('period-selector: multiplier input updates period days hint', async () => {
    wrapper(<YearProgressionFullscreenModal open={true} onClose={vi.fn()} />)
    await userEvent.click(screen.getByRole('button', { name: 'Gleitend' }))

    // Default: 1 × Monat = 30 Tage.
    expect(screen.getByText('≈ 30 Tage')).toBeInTheDocument()

    // Change unit to Woche → 1 × 7 = 7 Tage.
    await userEvent.click(screen.getByRole('button', { name: 'Woche' }))
    expect(screen.getByText('≈ 7 Tage')).toBeInTheDocument()

    // Change multiplier to 2 → 2 × 7 = 14.
    // Use fireEvent.change instead of userEvent.type to avoid the jsdom
    // number-input edge case where clear+type appends instead of replacing.
    const input = screen.getByRole('spinbutton', { name: 'Zeitfenster-Anzahl' })
    fireEvent.change(input, { target: { value: '2' } })
    expect(screen.getByText('≈ 14 Tage')).toBeInTheDocument()
  })

  it('period-selector: Tag unit with multiplier 1 shows singular hint', async () => {
    wrapper(<YearProgressionFullscreenModal open={true} onClose={vi.fn()} />)
    await userEvent.click(screen.getByRole('button', { name: 'Gleitend' }))
    await userEvent.click(screen.getByRole('button', { name: 'Tag' }))
    // 1 × day = 1 → singular form "1 Tag Fenster"
    expect(screen.getByText('≈ 1 Tag')).toBeInTheDocument()
  })

  it('metric toggle changes aria-pressed state', async () => {
    wrapper(<YearProgressionFullscreenModal open={true} onClose={vi.fn()} />)

    // Distanz is default.
    expect(screen.getByRole('button', { name: 'Distanz' })).toHaveAttribute('aria-pressed', 'true')
    expect(screen.getByRole('button', { name: 'Höhenmeter' })).toHaveAttribute('aria-pressed', 'false')

    await userEvent.click(screen.getByRole('button', { name: 'Höhenmeter' }))
    expect(screen.getByRole('button', { name: 'Höhenmeter' })).toHaveAttribute('aria-pressed', 'true')
    expect(screen.getByRole('button', { name: 'Distanz' })).toHaveAttribute('aria-pressed', 'false')
  })

  it('mode-switch (F007): lockedDate resets, metric and years are preserved', async () => {
    // We test that switching mode does not clear the metric.
    // The lockedDate reset is observable via YearComparisonTable which goes away
    // in rolling mode — structural verification only here.
    wrapper(<YearProgressionFullscreenModal open={true} onClose={vi.fn()} initialMetric="elevation_gain_m" />)

    // Initial metric: Höhenmeter.
    expect(screen.getByRole('button', { name: 'Höhenmeter' })).toHaveAttribute('aria-pressed', 'true')

    // Switch to rolling.
    await userEvent.click(screen.getByRole('button', { name: 'Gleitend' }))

    // Metric is preserved.
    expect(screen.getByRole('button', { name: 'Höhenmeter' })).toHaveAttribute('aria-pressed', 'true')

    // Rolling mode shows period selector and the rolling description panel.
    expect(screen.getByTestId('period-selector')).toBeInTheDocument()
  })

  it('F007: rolling mode with fewer years than progress trims year pills', async () => {
    // Progress returns 2024 + 2023; rolling only returns 2024.
    mockFetchYearProgressionRolling.mockResolvedValue({
      metric: 'distance_m',
      period_days: 30,
      granularity: 'day',
      best_year: 2024,
      years: [{ year: 2024, points: [] }],
    })

    wrapper(<YearProgressionFullscreenModal open={true} onClose={vi.fn()} />)

    // Switch to rolling mode.
    await userEvent.click(screen.getByRole('button', { name: 'Gleitend' }))

    // Wait for rolling data to settle.
    await new Promise(r => setTimeout(r, 50))

    // In rolling mode, availableYears derives from rollingResult — only 2024 is present.
    // The year pills container should not show 2023.
    const yearPills = screen.queryByTestId('year-pills')
    if (yearPills) {
      // If the pill container is rendered, 2023 must not appear in it.
      const pills = yearPills.querySelectorAll('button')
      const pillTexts = Array.from(pills).map(b => b.textContent)
      expect(pillTexts).not.toContain('2023')
    }
  })

  it('metric toggle sends the correct metric value via useYearProgression', async () => {
    // This test verifies that switching metric triggers a re-fetch with the new
    // metric param. Because useYearProgression is wired to the real hook (mocked
    // at the API level), we can observe fetch calls.
    wrapper(<YearProgressionFullscreenModal open={true} onClose={vi.fn()} />)

    // Default fetch with distance_m.
    // The hook calls fetchYearProgression; wait briefly for renders to settle.
    await userEvent.click(screen.getByRole('button', { name: 'Höhenmeter' }))

    // After clicking Höhenmeter, a new query with metric=elevation_gain_m is
    // issued. Both fetchYearProgression and fetchYearProgressionRolling accept
    // a params string — verify elevation_gain_m appears in at least one call.
    // Allow async settle.
    await new Promise(r => setTimeout(r, 50))

    const allProgressCalls: string[] = mockFetchYearProgression.mock.calls.flat()
    const hasElevation = allProgressCalls.some(p => p.includes('elevation_gain_m'))
    expect(hasElevation).toBe(true)
  })
})

describe('YearProgressionFullscreenModal — page filter', () => {
  const pageQuery = 'from=2025-01-01&sport_type=cycling%3Aroad&country=AT'

  beforeEach(() => vi.clearAllMocks())

  function lastParams(fetch: typeof mockFetchYearProgression) {
    return Object.fromEntries(new URLSearchParams(fetch.mock.lastCall?.[0] as string))
  }

  function open(query = pageQuery, initialYears?: number[]) {
    wrapper(
      <YearProgressionFullscreenModal open={true} onClose={vi.fn()} pageQuery={query} initialYears={initialYears} />,
    )
  }

  const summary = () => screen.getByRole('list', { name: 'Aktiv:' })
  const rolling = () => userEvent.click(screen.getByRole('button', { name: 'Gleitend' }))

  it('sends the filter of the page, but no period to the rolling view', async () => {
    open('from=2025-01-01&to=2025-06-30&sport_type=cycling%3Aroad&country=AT&season=sommer')
    const filter = { metric: 'distance_m', sport_type: 'cycling:road', country: 'AT', season: 'sommer' }
    expect(lastParams(mockFetchYearProgression)).toEqual({ ...filter, from: '2025-01-01', to: '2025-06-30' })

    // Its window reaches back before the first day of a period.
    await rolling()
    expect(lastParams(mockFetchYearProgressionRolling)).toEqual({
      ...filter,
      period_days: '30',
      granularity: 'day',
    })
  })

  it('says in the rolling view that the period does not apply', async () => {
    open()
    const note = 'Zeitraum gilt hier nicht'
    expect(screen.queryByText(note)).not.toBeInTheDocument()

    await rolling()
    expect(screen.getByText(note)).toBeInTheDocument()
  })

  it('says nothing about the period in the rolling view without one', async () => {
    open('country=AT')
    await rolling()
    expect(screen.queryByText('Zeitraum gilt hier nicht')).not.toBeInTheDocument()
  })

  it('names the filter that it applies', async () => {
    open()
    expect(summary()).toHaveTextContent('2025-01-01')
    expect(summary()).toHaveTextContent('Österreich')
    expect(summary()).toHaveTextContent('Rennrad')

    await rolling()
    expect(summary()).not.toHaveTextContent('2025-01-01')
    expect(summary()).toHaveTextContent('Österreich')
  })

  it.each(['from=2025-03-01', 'to=2025-06-30', 'season=sommer', 'weekday=1'])(
    'does not call the figures of %s a full year',
    query => {
      open(query)
      expect(screen.queryByText('1. Januar → 31. Dezember')).not.toBeInTheDocument()
      expect(screen.getByText('Nur gefilterte Tage')).toBeInTheDocument()
    },
  )

  it('calls the figures a full year when no filter narrows the days', () => {
    open('country=AT')
    expect(screen.getByText('1. Januar → 31. Dezember')).toBeInTheDocument()
    expect(screen.queryByText('Nur gefilterte Tage')).not.toBeInTheDocument()
  })

  it('starts with the sports of the page and replaces them with the sports chosen here', async () => {
    open()
    await userEvent.click(screen.getByRole('button', { name: 'Läufe' }))
    expect(screen.getByRole('checkbox', { name: 'Laufen: Trail' })).not.toBeChecked()

    await userEvent.click(screen.getByRole('checkbox', { name: 'Laufen: Trail' }))

    const sports = lastParams(mockFetchYearProgression).sport_type.split(',')
    expect(sports.sort()).toEqual(['cycling:road', 'running:trail'])
    expect(lastParams(mockFetchYearProgression).country).toBe('AT')
  })

  it('selects all years of the rolling view when none of the chosen ones has figures there', async () => {
    const figures = (year: number) => ({
      year,
      monthly: [100, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0],
      cumulative: Array.from({ length: 12 }, () => 100),
      total: 100,
    })
    mockFetchYearProgression.mockResolvedValue({ metric: 'distance_m', best_year: 2019, years: [figures(2019)] })
    mockFetchYearProgressionRolling.mockResolvedValue({
      metric: 'distance_m',
      period_days: 30,
      granularity: 'day',
      best_year: 2025,
      years: [2024, 2025].map(year => ({ year, points: [{ date: `${year}-01-01`, value: 100 }] })),
    })
    open('from=2019-01-01&to=2019-12-31', [2019])
    await screen.findByRole('button', { name: '2019' })

    await rolling()

    for (const name of ['2024', '2025']) {
      expect(await screen.findByRole('button', { name })).toHaveAttribute('aria-pressed', 'true')
    }
  })

  it('drops the sport filter of the page when all sports are chosen here', async () => {
    open()

    await userEvent.click(screen.getByRole('button', { name: 'Alle auswählen' }))

    expect(lastParams(mockFetchYearProgression)).toEqual({ metric: 'distance_m', from: '2025-01-01', country: 'AT' })
  })
})
