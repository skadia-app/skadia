import { useQuery } from '@tanstack/react-query'
import { useMemo } from 'react'
import { useTranslation } from 'react-i18next'
import { fetchWeightAnalysis } from '@/api/analytics'
import { addDays } from '@/lib/accountDay'
import { formatWeight } from '@/lib/units'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { useAccountToday } from '@/providers/UserProvider'
import { cn } from '@/lib/utils'
import { PointLabel, SLIDER_CLASS } from './PointLabel'
import { dayAndDate, daysBetween } from './relativeDay'
import { Section } from './Section'
import { SectionError } from './SectionError'
import { useScrub } from './useScrub'

const DAYS = 30

/** The weight of the last thirty days; undefined while it loads and without a point if there is none. */
export function useWeight() {
  const today = useAccountToday()
  const params = new URLSearchParams({ from: addDays(today, -DAYS), to: today }).toString()
  const query = useQuery({
    queryKey: ['analytics', 'weight-analysis', params],
    queryFn: () => fetchWeightAnalysis(params),
    staleTime: 5 * 60_000,
  })
  const points = useMemo(() => {
    if (query.data === undefined) return undefined
    // The last one of a day counts.
    const perDay = new Map(query.data?.points?.map(({ date, weight_kg }) => [date.slice(0, 10), weight_kg]))
    return [...perDay].map(([date, kg]) => ({ date, kg }))
  }, [query.data])
  return {
    points,
    failed: query.isError && query.data === undefined,
    retry: () => void query.refetch(),
  }
}

/** A narrow line with the last weight and how it changed. */
export function Weight({ weight, className }: { weight: ReturnType<typeof useWeight>; className?: string }) {
  const { t } = useTranslation()
  const today = useAccountToday()
  const { options } = useUnitFormatters()
  const { points, failed, retry } = weight

  if (failed) {
    return (
      <Section title={t('dashboardPage.weight')} className={className}>
        <div className="mt-2">
          <SectionError message={t('dashboardPage.errors.weight')} onRetry={retry} />
        </div>
      </Section>
    )
  }
  if (!points?.length) return null

  const first = points[0]
  const last = points[points.length - 1]
  const change = last.kg - first.kg
  const changeText = formatWeight(Math.abs(change), options)
  // No sign for what is rounded to nothing.
  const sign = changeText === formatWeight(0, options) ? '' : change > 0 ? '+' : '−'

  return (
    <Section
      title={t('dashboardPage.weight')}
      to="/analytics/health"
      center
      className={className}
      action={
        <span className="flex min-w-0 flex-1 items-center justify-end gap-5">
          {points.length > 1 && <WeightLine points={points} today={today} />}
          <span className="shrink-0 text-right text-[13px]/5 tabular-nums">
            <span className="block text-[17px] font-semibold text-neutral-900 dark:text-neutral-100">
              {formatWeight(last.kg, options)}
            </span>
            {points.length > 1 &&
              t('dashboardPage.weightChange', {
                change: `${sign}${changeText}`,
                count: daysBetween(first.date, last.date),
              })}
          </span>
        </span>
      }
    />
  )
}

interface WeightPoint {
  date: string
  kg: number
}

/** The course of the weight between its highest and its lowest value, at least one kilogram apart. */
function WeightLine({ points, today }: { points: WeightPoint[]; today: string }) {
  const { t } = useTranslation()
  const { options } = useUnitFormatters()
  const weights = points.map(({ kg }) => kg)
  const highest = Math.max(...weights)
  const lowest = Math.min(...weights)
  const range = Math.max(highest - lowest, 1)
  const middle = (highest + lowest) / 2
  const day = ({ date }: WeightPoint) => DAYS - daysBetween(date, today)
  const place = (point: WeightPoint) => [(day(point) / DAYS) * 100, 50 - ((point.kg - middle) / range) * 100] as const
  const { point, frame, slider } = useScrub(points, day, DAYS)
  const text = ({ date, kg }: WeightPoint) => `${formatWeight(kg, options)}, ${dayAndDate(date)}`
  const [x, y] = place(point ?? points[points.length - 1])

  return (
    <span className="flex min-w-0 max-w-80 flex-1 gap-2">
      <span
        aria-hidden="true"
        className="-my-2 flex shrink-0 flex-col justify-between text-right text-xs/4 tabular-nums"
      >
        <span>{formatWeight(middle + range / 2, options)}</span>
        <span>{formatWeight(middle - range / 2, options)}</span>
      </span>
      {/* Above the link that covers the section. */}
      <span className="relative z-10 mr-1.5 h-9 min-w-0 flex-1 touch-pan-y" {...frame}>
        <span aria-hidden="true" className="absolute inset-0 border-y border-neutral-200 dark:border-neutral-800" />
        <svg
          aria-hidden="true"
          viewBox="0 0 100 100"
          preserveAspectRatio="none"
          className="absolute inset-0 h-full w-full overflow-visible"
        >
          <path
            d={points.map((each, i) => `${i ? 'L' : 'M'}${place(each).join(' ')}`).join('')}
            fill="none"
            strokeWidth={2}
            strokeLinejoin="round"
            strokeLinecap="round"
            vectorEffect="non-scaling-stroke"
            className="stroke-neutral-400 dark:stroke-neutral-500"
          />
        </svg>
        <span
          aria-hidden="true"
          style={{ left: `${x}%`, top: `${y}%` }}
          className={cn(
            'absolute size-2.5 -translate-x-1/2 -translate-y-1/2 rounded-full ring-2 ring-white dark:ring-neutral-950',
            point ? 'bg-accent-DEFAULT' : 'bg-neutral-900 dark:bg-neutral-100',
          )}
        />
        <span
          {...slider}
          aria-label={t('dashboardPage.weightCurve')}
          aria-valuetext={text(point ?? points[0])}
          className={cn(SLIDER_CLASS, '-inset-y-3 rounded')}
        />
        {/* Above the whole line, which is too low for a label within it. */}
        {point && <PointLabel text={text(point)} x={`${x}%`} y={0} edge="0rem" />}
      </span>
    </span>
  )
}
