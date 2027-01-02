import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { fetchLifetimeStats, fetchYearlyOverview, type LifetimeStats } from '@/api/analytics'
import { yearOf } from '@/lib/accountDay'
import { MeasureSwitch } from './MeasureSwitch'
import { useMeasureText, type Measure, type Sums } from './measures'
import { Section } from './Section'

/** The same day a year before; the 28th for 29 February. */
function yearBefore(day: string): string {
  const before = `${yearOf(day) - 1}${day.slice(4)}`
  return day.endsWith('-02-29') ? before.replace(/29$/, '28') : before
}

function useYear(from: string, to: string, enabled = true) {
  const params = new URLSearchParams({ from, to }).toString()
  return useQuery({
    queryKey: ['lifetime-stats', params],
    queryFn: () => fetchLifetimeStats(params),
    staleTime: 5 * 60_000,
    enabled,
  })
}

/** The shown year and the one before, which is cut at the same day while the year runs. */
export function useYears(today: string) {
  const thisYear = yearOf(today)
  const current = useYear(`${thisYear}-01-01`, today)
  const empty = current.data?.total_activities === 0

  const overview = useQuery({
    queryKey: ['yearly-overview', ''],
    queryFn: () => fetchYearlyOverview(''),
    staleTime: 5 * 60_000,
    enabled: empty,
  })
  const years = overview.data?.filter(row => row.count > 0 && row.year < thisYear).map(row => row.year) ?? []
  const last = empty && years.length > 0 ? Math.max(...years) : null
  const whole = useYear(`${last ?? thisYear}-01-01`, `${last ?? thisYear}-12-31`, last !== null)

  const year = empty ? last : thisYear
  const before = useYear(
    `${(year ?? thisYear) - 1}-01-01`,
    empty ? `${(year ?? thisYear) - 1}-12-31` : yearBefore(today),
    current.data !== undefined && year !== null,
  )

  const used = [current, before, ...(empty ? [overview, whole] : [])]
  return {
    /** Null if no year has an activity that counts. */
    year: overview.data ? year : (year ?? thisYear),
    running: !empty,
    stats: empty ? whole.data : current.data,
    before: before.data,
    failed: used.some(query => query.isError && !query.data),
    retry: () => used.filter(query => query.isError).forEach(query => void query.refetch()),
  }
}

export const yearSums = (stats: LifetimeStats): Sums => ({
  time: stats.total_moving_time_s,
  distance: stats.total_distance_m,
  ascent: stats.total_elevation_m,
  descent: stats.total_elevation_loss_m,
  deducted: stats.lifts_deducted ?? {},
})

/** What the year brought so far, compared with the year before. */
export function YearSummary({
  year,
  running,
  stats,
  before,
  measures,
  measure,
  onMeasure,
}: {
  year: number
  running: boolean
  stats: LifetimeStats
  before: LifetimeStats
  measures: readonly Measure[]
  measure: Measure
  onMeasure: (measure: Measure) => void
}) {
  const { t } = useTranslation()
  const text = useMeasureText()
  const title = t('dashboardPage.year', { year })
  const sums = yearSums(stats)
  const earlier = before.total_activities > 0 ? yearSums(before) : null
  // The note belongs to the comparison: it also counts if only the earlier total is smaller.
  const deducted = Object.fromEntries(measures.map(key => [key, !!sums.deducted[key] || !!earlier?.deducted[key]]))

  return (
    <Section title={title}>
      <div className="mt-1">
        <MeasureSwitch
          label={title}
          measures={measures}
          chosen={measure}
          onChoose={onMeasure}
          sums={{ ...sums, deducted }}
          large
          detail={key =>
            earlier
              ? t(running ? 'dashboardPage.yearBeforeSameDay' : 'dashboardPage.yearBefore', {
                  year: year - 1,
                  value: text.total(key, earlier[key]),
                })
              : undefined
          }
        />
      </div>
    </Section>
  )
}
