import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import '@testing-library/jest-dom'
import i18n from 'i18next'
import type { ReactNode } from 'react'
import { useRef } from 'react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fetchHRVCorrelation, fetchRunningFormBaseline } from '@/api/analytics'
import { FILTER_SUPPORT } from '@/components/analytics/filters/filterSupport'
import { TabFilterNote } from '@/components/analytics/filters/FilterNotes'
import { HealthRangeProvider } from '@/components/analytics/filters/HealthRangeContext'
import HRVCorrelationChart from '@/components/analytics/health/HRVCorrelationChart'
import HealthTab from '@/pages/analytics/HealthTab'
import InsightsTab from '@/pages/analytics/InsightsTab'
import StatsTab from '@/pages/analytics/StatsTab'
import TrainingTab from '@/pages/analytics/TrainingTab'

// Each analysis of a tab stands in with its name.
const stub = vi.hoisted(() => (name: string) => () => ({ default: () => name }))

vi.mock('@/components/analytics/training/PMCChartExtended', stub('PMCChartExtended'))
vi.mock('@/components/analytics/training/YearProgressionChart', stub('YearProgressionChart'))
vi.mock('@/components/analytics/training/TrainingVolumeChart', stub('TrainingVolumeChart'))
vi.mock('@/components/analytics/training/ZoneDistributionChart', stub('ZoneDistributionChart'))
vi.mock('@/components/analytics/training/PowerDurationCurve', stub('PowerDurationCurve'))
// As for an account without running dynamics, which it shows nothing for.
vi.mock('@/components/analytics/RunningFormTrend', () => ({ default: () => null }))
vi.mock('@/components/analytics/stats/LifetimeStats', stub('LifetimeStats'))
vi.mock('@/components/analytics/stats/EddingtonChart', stub('EddingtonChart'))
vi.mock('@/components/analytics/stats/StreaksDisplay', stub('StreaksDisplay'))
vi.mock('@/components/analytics/stats/DistributionCharts', stub('DistributionCharts'))
vi.mock('@/components/analytics/stats/YearlyOverview', stub('YearlyOverview'))
vi.mock('@/components/analytics/health/HealthMetricsGrid', stub('HealthMetricsGrid'))
vi.mock('@/components/analytics/health/HRVAnalysis', stub('HRVAnalysisChart'))
vi.mock('@/components/analytics/health/SleepAnalysis', stub('SleepAnalysisChart'))
vi.mock('@/components/analytics/health/WeightChart', stub('WeightChart'))
vi.mock('@/components/analytics/health/StressChart', stub('StressChart'))
vi.mock('@/components/analytics/health/SpO2Chart', stub('SpO2Chart'))
vi.mock('@/components/analytics/health/GlucoseChart', stub('GlucoseChart'))
vi.mock('@/components/analytics/health/BloodPressureChart', stub('BloodPressureChart'))
vi.mock('@/components/analytics/health/FitnessAgeChart', stub('FitnessAgeChart'))
vi.mock('@/components/analytics/ReadinessCard', stub('ReadinessCardFull'))
vi.mock('@/components/analytics/insights/WarningsPanel', stub('WarningsPanel'))
vi.mock('@/components/analytics/insights/FitnessProjection', stub('FitnessProjection'))
vi.mock('@/components/analytics/insights/TrainingClusters', stub('TrainingClusters'))
vi.mock('@/components/analytics/insights/CorrelationsPanel', stub('CorrelationsPanel'))

vi.mock('@/api/analytics', () => ({
  fetchHRVCorrelation: vi.fn(async () => ({ points: [], correlation: 0, interpretation: 'none' })),
  fetchRunningFormBaseline: vi.fn(),
  fetchRunningFormTrend: vi.fn(async () => ({ points: [] })),
  refreshInsights: vi.fn(),
  fetchLifetimeStats: vi.fn(async () => ({
    total_distance_m: 1000,
    moon_trips: 0,
    everest_count: 0,
    everest_count_down: 0,
    current_day_streak: 2,
    max_day_streak: 5,
  })),
}))
vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'en', units: 'metric' }),
  useAccountToday: () => '2026-06-15',
}))
vi.mock('@/hooks/useECharts', () => ({ useECharts: () => useRef<HTMLDivElement>(null) }))

type Tab = keyof typeof FILTER_SUPPORT

const notApplied = /^Filter does not apply here/
// Analyses that sit inside another one.
const NESTED = ['LifetimeStreaks', 'YearProgressionRolling']
// Analyses that place their note themselves, since they can show nothing.
const SELF_NOTED = ['RunningFormTrend']

function show(content: ReactNode, search: string) {
  return render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={[`/analytics/training${search}`]}>{content}</MemoryRouter>
    </QueryClientProvider>,
  )
}

beforeEach(async () => {
  vi.clearAllMocks()
  await i18n.changeLanguage('en')
})

describe('the table of analyses and what they take from the filter', () => {
  const sources = import.meta.glob<string>('../../../../pages/analytics/*Tab.tsx', {
    query: '?raw',
    import: 'default',
    eager: true,
  })
  const source = (name: string) => sources[`../../../../pages/analytics/${name}.tsx`]
  const TABS: Record<Tab, string> = {
    training: 'TrainingTab',
    health: 'HealthTab',
    stats: 'StatsTab',
    insights: 'InsightsTab',
  }
  // Elements of the tabs that show no analysis.
  const FRAME = [
    'CardSkeleton',
    'ErrorBoundary',
    'HealthRangePresetBar',
    'HealthRangeProvider',
    'PanelFilterNote',
    'Suspense',
    'TabFilterNote',
  ]

  it('covers every tab but the records, which have their own filter', () => {
    expect(Object.keys(sources).map(path => path.split('/').pop())).toEqual(
      [...Object.values(TABS), 'PersonalRecordsTab'].map(name => `${name}.tsx`).sort(),
    )
  })

  it.each(Object.entries(TABS) as Array<[Tab, string]>)('has an entry for each analysis of %s', (tab, name) => {
    const elements = [...source(name).matchAll(/<([A-Z]\w*)/g)].map(match => match[1])
    const analyses = [...new Set(elements)].filter(element => !FRAME.includes(element))
    expect(analyses.sort()).toEqual(
      Object.keys(FILTER_SUPPORT[tab])
        .filter(entry => !NESTED.includes(entry))
        .sort(),
    )
  })
})

// What leaves the filter aside, written out: the table must not be its own measure.
const UNFILTERED: Record<Tab, string[]> = {
  training: ['PMCChartExtended', 'PowerDurationCurve', 'RunningFormTrend'],
  health: [
    'BloodPressureChart',
    'FitnessAgeChart',
    'GlucoseChart',
    'HRVAnalysisChart',
    'HRVCorrelationChart',
    'HealthMetricsGrid',
    'SleepAnalysisChart',
    'SpO2Chart',
    'StressChart',
    'WeightChart',
  ],
  stats: ['LifetimeStreaks', 'StreaksDisplay', 'YearlyOverview'],
  insights: ['CorrelationsPanel', 'FitnessProjection', 'ReadinessCardFull', 'TrainingClusters', 'WarningsPanel'],
}

it.each(Object.keys(UNFILTERED) as Tab[])('marks exactly the analyses of %s that ignore the filter', tab => {
  const none = Object.entries(FILTER_SUPPORT[tab])
    .filter(([, support]) => support === 'none')
    .map(([panel]) => panel)
  expect(none.sort()).toEqual([...UNFILTERED[tab]].sort())
})

describe('tabs that apply the filter to some analyses', () => {
  it.each([
    ['training', TrainingTab],
    ['stats', StatsTab],
  ] as const)('%s notes each analysis that leaves it aside', (tab, Content) => {
    show(<Content />, '?sport_type=cycling')
    const shown = Object.entries(FILTER_SUPPORT[tab]).filter(
      ([panel]) => !NESTED.includes(panel) && !SELF_NOTED.includes(panel),
    )
    for (const [panel] of shown) {
      const section = screen.getByText(panel).closest('section') as HTMLElement
      expect({ panel, noted: !!within(section).queryByRole('button', { name: notApplied }) }).toEqual({
        panel,
        noted: UNFILTERED[tab].includes(panel),
      })
    }
  })

  it.each([
    ['training', TrainingTab],
    ['stats', StatsTab],
  ] as const)('%s notes nothing without a filter', (_tab, Content) => {
    show(<Content />, '')
    expect(screen.queryByRole('button', { name: notApplied })).not.toBeInTheDocument()
  })
})

describe('tabs on which no analysis applies the filter', () => {
  it.each([
    ['health', HealthTab],
    ['insights', InsightsTab],
  ] as const)('%s says so once', (_tab, Content) => {
    show(<Content />, '?from=2025-01-01&sport_type=cycling')
    expect(screen.getAllByRole('button', { name: notApplied })).toHaveLength(1)
  })

  it.each([
    ['health', HealthTab],
    ['insights', InsightsTab],
  ] as const)('%s says nothing without a filter', (_tab, Content) => {
    show(<Content />, '')
    expect(screen.queryByRole('button', { name: notApplied })).not.toBeInTheDocument()
  })
})

describe('the streaks of the lifetime figures', () => {
  it('are noted beside their heading', async () => {
    const { default: LifetimeStats } = await vi.importActual<
      typeof import('@/components/analytics/stats/LifetimeStats')
    >('@/components/analytics/stats/LifetimeStats')
    show(<LifetimeStats />, '?sport_type=cycling')
    const heading = await screen.findByRole('heading', { name: 'Streaks' })
    expect(within(heading.parentElement as HTMLElement).getByRole('button', { name: notApplied })).toBeInTheDocument()
  })
})

describe('the running form', () => {
  async function showRunningForm(activities: number) {
    vi.mocked(fetchRunningFormBaseline).mockResolvedValue({
      duty_factor_median: null,
      vertical_ratio_median: null,
      gct_asymmetry_median: null,
      activity_count: activities,
    })
    const { default: RunningFormTrend } = await vi.importActual<
      typeof import('@/components/analytics/RunningFormTrend')
    >('@/components/analytics/RunningFormTrend')
    return show(<RunningFormTrend />, '?sport_type=cycling')
  }

  it('carries its note while it shows something', async () => {
    await showRunningForm(3)
    await waitFor(() => expect(fetchRunningFormBaseline).toHaveBeenCalled())
    expect(await screen.findByRole('button', { name: notApplied })).toBeInTheDocument()
  })

  it('leaves no card behind, note or not, when it shows nothing', async () => {
    const view = await showRunningForm(0)
    await waitFor(() => expect(view.container).toBeEmptyDOMElement())
    view.unmount()

    show(<TrainingTab />, '?sport_type=cycling')
    const card = [...document.querySelectorAll('section')].at(-1) as HTMLElement
    expect(card).toBeEmptyDOMElement()
    expect(card).toHaveClass('empty:hidden')
  })
})

describe('the note', () => {
  it('names what it does and opens the filter panel', () => {
    const opened = vi.fn()
    window.addEventListener('analytics:open-filter-panel', opened)
    show(<TabFilterNote tab="health" />, '?sport_type=cycling')
    fireEvent.click(screen.getByRole('button', { name: 'Filter does not apply here, Open filters' }))
    expect(opened).toHaveBeenCalledOnce()
    window.removeEventListener('analytics:open-filter-panel', opened)
  })
})

describe('HRV and training load', () => {
  it('asks for the days of the health tab and sends no filter', async () => {
    show(
      <HealthRangeProvider>
        <HRVCorrelationChart />
      </HealthRangeProvider>,
      '?from=2025-01-01&to=2025-12-31&sport_type=cycling',
    )
    await waitFor(() => expect(fetchHRVCorrelation).toHaveBeenCalledWith('from=2026-05-16&to=2026-06-15'))
  })
})
