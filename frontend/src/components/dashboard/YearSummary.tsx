import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { fetchLifetimeStats, fetchYearlyOverview, type LifetimeStats } from '@/api/analytics'
import { yearOf } from '@/lib/accountDay'
import { fmtNumber } from '@/lib/format'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { useAccountToday } from '@/providers/UserProvider'
import { SectionError } from './SectionError'
import { Skeleton } from './Skeleton'
import { useElevationDirection, type ElevationDirection } from './useElevationDirection'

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
function useYears(today: string) {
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

/** What the year brought so far, compared with the year before. */
export function YearSummary() {
  const { t } = useTranslation()
  const today = useAccountToday()
  const { year, running, stats, before, failed, retry } = useYears(today)
  const { direction, setDirection } = useElevationDirection()
  const { formatElevation, formatDistanceCompact } = useUnitFormatters()

  if (failed) return <SectionError message={t('dashboardPage.errors.year')} onRetry={retry} />
  if (year === null) return null
  if (!stats || !before) return <Skeleton className="h-40" />

  const elevation = ({ total_elevation_m, total_elevation_loss_m }: LifetimeStats) =>
    formatElevation(direction === 'ascent' ? total_elevation_m : total_elevation_loss_m)
  const hours = ({ total_moving_time_s }: LifetimeStats) =>
    fmtNumber(Math.round(total_moving_time_s / 3600), { style: 'unit', unit: 'hour', unitDisplay: 'long' })
  const compared = before.total_activities > 0
  const earlier = (value: string) =>
    compared ? t('dashboardPage.yearBeforeValue', { year: year - 1, value }) : undefined
  // The note belongs to the comparison: it also counts if only the earlier total is smaller.
  const deducted = (total: 'distance' | ElevationDirection) =>
    !!stats.lifts_deducted?.[total] || (compared && !!before.lifts_deducted?.[total])

  return (
    <section aria-labelledby="dashboard-year">
      <div className="flex flex-wrap items-start justify-between gap-x-6 gap-y-3">
        <div>
          <h2
            id="dashboard-year"
            className="text-2xl font-semibold tracking-tight text-balance tabular-nums text-neutral-900 sm:text-3xl dark:text-neutral-100"
          >
            {t(`dashboardPage.yearTitle.${direction}`, { value: elevation(stats), year })}
          </h2>
          <p className="mt-1.5 text-[15px] text-neutral-600 dark:text-neutral-400">
            {deducted(direction) && `${t('dashboardPage.withoutLiftsSentence')} `}
            {compared &&
              t(running ? 'dashboardPage.yearBeforeSameDay' : 'dashboardPage.yearBefore', {
                year: year - 1,
                value: elevation(before),
              })}
          </p>
        </div>
        <DirectionSwitch direction={direction} onChange={setDirection} />
      </div>
      <dl className="mt-6 grid grid-cols-1 gap-x-8 gap-y-4 sm:grid-cols-3">
        <Total
          label={t('dashboardPage.activities')}
          value={fmtNumber(stats.total_activities)}
          before={earlier(fmtNumber(before.total_activities))}
        />
        <Total
          label={`${t('dashboardPage.distance')}${deducted('distance') ? ` ${t('dashboardPage.withoutLifts')}` : ''}`}
          value={formatDistanceCompact(stats.total_distance_m, 0)}
          before={earlier(formatDistanceCompact(before.total_distance_m, 0))}
        />
        <Total label={t('dashboardPage.movingTime')} value={hours(stats)} before={earlier(hours(before))} />
      </dl>
    </section>
  )
}

function Total({ label, value, before }: { label: string; value: string; before?: string }) {
  return (
    <div>
      <dt className="text-sm text-neutral-600 dark:text-neutral-400">{label}</dt>
      <dd className="text-xl font-semibold tabular-nums text-neutral-900 dark:text-neutral-100">{value}</dd>
      {before && <dd className="text-sm tabular-nums text-neutral-600 dark:text-neutral-400">{before}</dd>}
    </div>
  )
}

function DirectionSwitch({
  direction,
  onChange,
}: {
  direction: ElevationDirection
  onChange: (direction: ElevationDirection) => void
}) {
  const { t } = useTranslation()
  return (
    <div role="group" aria-label={t('dashboardPage.elevation')} className="flex gap-1">
      {(['ascent', 'descent'] as const).map(option => (
        <button
          key={option}
          type="button"
          aria-pressed={direction === option}
          onClick={() => onChange(option)}
          className="min-h-10 cursor-pointer rounded-lg px-3 text-sm font-medium text-neutral-600 hover:text-neutral-900 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT aria-pressed:bg-neutral-100 aria-pressed:text-neutral-900 dark:text-neutral-400 dark:hover:text-neutral-100 dark:aria-pressed:bg-neutral-800 dark:aria-pressed:text-neutral-100"
        >
          {t(`dashboardPage.${option}`)}
        </button>
      ))}
    </div>
  )
}
