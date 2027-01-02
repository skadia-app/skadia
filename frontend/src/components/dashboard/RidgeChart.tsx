import { useMemo, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import type { YearRidge } from '@/api/analytics'
import { yearOf } from '@/lib/accountDay'
import { fmtDate } from '@/lib/format'
import { cn } from '@/lib/utils'
import { useMeasureText, type Measure } from './measures'
import { SLIDER_CLASS } from './PointLabel'
import { ridgeView, yearsFor } from './ridgeView'
import { useElementSize } from './useElementSize'
import type { useScrub } from './useScrub'
import { trainingSums } from './TrainingWeek'
import { newestYears, weekMiddle, WEEKS } from './yearRidge'

/** Below this width of a month its name has one letter. */
const MONTH_WIDTH = 34

/** Shades from the year at the back to the one before the shown year. */
const SHADES =
  '[--back:#e3e7e4] [--front:#6d8579] dark:[--back:#252a27] dark:[--front:#5f766b] [--line:white] dark:[--line:var(--color-neutral-950)]'

/** Each year as a mountain range of its weeks, the shown one in front. */
export function RidgeChart({
  ridge,
  measure,
  week,
  weekText,
  scrub: { frame, slider },
}: {
  ridge: YearRidge
  measure: Measure
  week: number
  weekText: string
  scrub: Pick<ReturnType<typeof useScrub<number>>, 'frame' | 'slider'>
}) {
  const { t } = useTranslation()
  const text = useMeasureText()
  const whole = useRef<HTMLDivElement>(null)
  const plot = useRef<HTMLDivElement>(null)
  const { width } = useElementSize(plot)
  // Not by the width of the plot: it depends on the totals of the years shown.
  const count = yearsFor(useElementSize(whole).width)
  const years = useMemo(() => newestYears(ridge, count), [ridge, count])
  const view = useMemo(() => {
    if (width <= 0) return null
    const ranges = years.map(({ year, data }) => {
      const weeks = WEEKS.map(() => 0)
      for (const sums of data?.weeks ?? []) weeks[sums.week - 1] = trainingSums(sums)[measure]
      return { weeks, until: year === yearOf(ridge.today) ? ridge.today : undefined }
    })
    return ridgeView(ranges, width, count)
  }, [years, ridge.today, measure, width, count])

  const total = (index: number) => {
    const { data } = years[index]
    return text.total(measure, data ? trainingSums(data.total)[measure] : 0)
  }
  const month = width / 12 < MONTH_WIDTH ? 'narrow' : 'short'
  const x = weekMiddle(week) * width
  const label = (index: number) =>
    cn(
      'absolute -translate-y-full text-xs/4 tabular-nums',
      index === 0 ? 'font-semibold text-accent-600 dark:text-accent-400' : 'text-neutral-600 dark:text-neutral-400',
    )

  return (
    <>
      <ul className="sr-only">
        {years.map(({ year }, index) => (
          <li key={year}>{`${year}: ${total(index)}`}</li>
        ))}
      </ul>
      <div ref={whole} className="grid grid-cols-[auto_minmax(0,1fr)_auto] gap-x-2 sm:gap-x-3">
        {/* The hidden text gives the labels their width. */}
        <div aria-hidden="true" className="relative text-xs/4 tabular-nums">
          <span className="invisible font-semibold">0000</span>
          {view?.base.map((y, index) => (
            <span key={years[index].year} className={cn(label(index), 'left-0')} style={{ top: y }}>
              {years[index].year}
            </span>
          ))}
        </div>
        <div ref={plot} className="relative touch-pan-y" style={{ height: view?.height ?? 300 }} {...frame}>
          {view && (
            <svg aria-hidden="true" className={cn('absolute inset-0 h-full w-full overflow-visible', SHADES)}>
              {view.ranges
                .map(({ edge, area }, index) => {
                  // From 0 for the year before the shown one to 1 for the oldest.
                  const back = years.length > 2 ? (index - 1) / (years.length - 2) : 0
                  return (
                    <g key={years[index].year}>
                      <path
                        d={area}
                        className={index === 0 ? 'fill-accent-DEFAULT' : undefined}
                        style={
                          index === 0
                            ? undefined
                            : { fill: `color-mix(in oklab, var(--back) ${Math.round(back * 100)}%, var(--front))` }
                        }
                      />
                      <path d={edge} fill="none" stroke="var(--line)" strokeWidth={1.5} strokeLinejoin="round" />
                    </g>
                  )
                })
                .reverse()}
              <path
                d={`M${x.toFixed(1)} 0V${view.height}`}
                className="stroke-neutral-900 dark:stroke-neutral-100"
                strokeWidth={1.5}
              />
            </svg>
          )}
          {view && (
            <div
              {...slider}
              aria-label={t('dashboardPage.ridge.weeks')}
              aria-valuemin={1}
              aria-valuemax={WEEKS.length}
              aria-valuenow={week}
              aria-valuetext={weekText}
              className={cn(SLIDER_CLASS, 'top-0')}
            />
          )}
        </div>
        <div aria-hidden="true" className="relative text-right text-xs/4 tabular-nums">
          {years.map(({ year }, index) => (
            <span key={year} className="invisible block h-0 overflow-hidden font-semibold">
              {total(index)}
            </span>
          ))}
          {view?.base.map((y, index) => (
            <span key={years[index].year} className={cn(label(index), 'right-0 whitespace-nowrap')} style={{ top: y }}>
              {total(index)}
            </span>
          ))}
        </div>
        <div aria-hidden="true" className="col-start-2 mt-1.5 flex text-xs/4 text-neutral-600 dark:text-neutral-400">
          {Array.from({ length: 12 }, (_, index) => (
            <span key={index} className="min-w-0 flex-1 text-center">
              {fmtDate(new Date(Date.UTC(2025, index, 15)).toISOString(), { month }, 'UTC')}
            </span>
          ))}
        </div>
      </div>
    </>
  )
}
