/** What an analysis takes from the page filter. */
export type FilterSupport = 'all' | 'allButPeriod' | 'none'

/**
 * Which analyses apply the page filter. Only this table says so, and the notes on
 * the tabs follow from it. A test fails when a tab shows an analysis without an
 * entry here. The records and summits have filters of their own.
 */
export const FILTER_SUPPORT = {
  training: {
    PMCChartExtended: 'none',
    YearProgressionChart: 'all',
    // The rolling view of the large year comparison. Its window reaches back before
    // the first day of a period, which the server would cut off.
    YearProgressionRolling: 'allButPeriod',
    TrainingVolumeChart: 'all',
    ZoneDistributionChart: 'all',
    PowerDurationCurve: 'none',
    RunningFormTrend: 'none',
  },
  health: {
    HealthMetricsGrid: 'none',
    HRVAnalysisChart: 'none',
    SleepAnalysisChart: 'none',
    WeightChart: 'none',
    StressChart: 'none',
    SpO2Chart: 'none',
    GlucoseChart: 'none',
    BloodPressureChart: 'none',
    FitnessAgeChart: 'none',
    HRVCorrelationChart: 'none',
  },
  stats: {
    LifetimeStats: 'all',
    // The streaks inside the lifetime figures.
    LifetimeStreaks: 'none',
    EddingtonChart: 'all',
    StreaksDisplay: 'none',
    DistributionCharts: 'all',
    YearlyOverview: 'none',
  },
  insights: {
    ReadinessCardFull: 'none',
    WarningsPanel: 'none',
    FitnessProjection: 'none',
    TrainingClusters: 'none',
    CorrelationsPanel: 'none',
  },
} satisfies Record<string, Record<string, FilterSupport>>

export type FilterTab = keyof typeof FILTER_SUPPORT

/** Whether no analysis of the tab applies the filter, so that one note serves for all. */
export function isUnfilteredTab(tab: FilterTab): boolean {
  return Object.values<FilterSupport>(FILTER_SUPPORT[tab]).every(support => support === 'none')
}

/** The query of the page filter as far as an analysis applies it. */
export function supportedQuery(support: 'all' | 'allButPeriod', query: string): string {
  if (support === 'all') return query
  const params = new URLSearchParams(query)
  params.delete('from')
  params.delete('to')
  return params.toString()
}
