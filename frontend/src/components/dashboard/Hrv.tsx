import { useMemo } from 'react'
import { useTranslation } from 'react-i18next'
import type { HRVToday } from '@/api/analytics'
import { fmtNumber } from '@/lib/format'
import { cn } from '@/lib/utils'
import { Gauge } from './Gauge'
import { HEALTH_BODY } from './healthLayout'
import { HRV_LEVELS, hrvStage } from './hrvStage'
import { PointLabel, SLIDER_CLASS } from './PointLabel'
import { dayAndDate, weekday } from './relativeDay'
import { Section } from './Section'
import { useScrub } from './useScrub'

/** With fewer nights the mean is shown, but not judged or compared. */
const MIN_NIGHTS = 3

/** The HRV of the last seven days within the normal range of the device. */
export function Hrv({ hrv, mean, className }: { hrv: HRVToday; mean: number; className?: string }) {
  const { t } = useTranslation()
  const { limits } = hrv
  const nights = hrv.days?.filter(day => day.rmssd_ms !== null).length ?? 0
  // An older server tells no nights, and sends a mean only if there are enough.
  const enough = nights === 0 || nights >= MIN_NIGHTS
  const stage = enough && limits && hrvStage(mean, limits)
  const value = fmtNumber(Math.round(mean))

  return (
    <Section
      title={t('dashboardPage.hrv')}
      to="/analytics/health"
      className={className}
      action={
        <span className="text-right">
          {[
            nights > 0 && t('dashboardPage.nights', { count: nights }),
            enough &&
              (limits
                ? t('dashboardPage.normalRange', {
                    from: fmtNumber(Math.round(limits.balanced_lower_ms)),
                    to: fmtNumber(Math.round(limits.balanced_upper_ms)),
                  })
                : compareHRV(mean, hrv, t)),
          ]
            .filter(Boolean)
            .join(', ')}
        </span>
      }
    >
      <div className={HEALTH_BODY}>
        {stage ? (
          <Gauge
            levels={HRV_LEVELS}
            present={stage.level}
            position={stage.position}
            value={value}
            unit="ms"
            word={t(`dashboardPage.hrvLevels.${HRV_LEVELS[stage.level].word}`)}
          />
        ) : (
          <p className="text-[44px]/none font-semibold tracking-tight tabular-nums text-neutral-900 dark:text-neutral-100">
            {value}
            <span className="ml-1 text-[17px] font-medium tracking-normal text-neutral-600 dark:text-neutral-400">
              ms
            </span>
          </p>
        )}
        {nights > 0 && <Nights days={hrv.days} />}
      </div>
    </Section>
  )
}

function compareHRV(mean: number, { baseline_ms }: HRVToday, t: ReturnType<typeof useTranslation>['t']) {
  if (baseline_ms === null) return undefined
  // Both rounded, so that the difference fits the value next to it.
  const difference = Math.round(mean) - Math.round(baseline_ms)
  if (difference === 0) return t('dashboardPage.hrvNormal')
  return t(difference > 0 ? 'dashboardPage.hrvAbove' : 'dashboardPage.hrvBelow', { value: Math.abs(difference) })
}

/** Less than this between the lowest and the highest value looks the same. */
const MIN_RANGE_MS = 8

/** A point with its value for each night, with a dotted line over the nights without a value. */
function Nights({ days }: { days: HRVToday['days'] }) {
  const { t } = useTranslation()
  const values = useMemo(
    () => days.flatMap(({ date, rmssd_ms }, i) => (rmssd_ms === null ? [] : [{ i, date, value: rmssd_ms }])),
    [days],
  )
  const { point, frame, slider } = useScrub(values, ({ i }) => i + 0.5, days.length)
  const highest = Math.max(...values.map(({ value }) => value))
  const lowest = Math.min(...values.map(({ value }) => value))
  const range = Math.max(highest - lowest, MIN_RANGE_MS)
  const middle = (highest + lowest) / 2
  // In percent of the room above the days.
  const x = (i: number) => ((i + 0.5) / days.length) * 100
  const y = (value: number) => 50 - ((value - middle) / range) * 100
  const last = values[values.length - 1]
  const ms = (value: number) => `${fmtNumber(Math.round(value))} ms`
  const text = ({ date, value }: (typeof values)[number]) => `${ms(value)}, ${dayAndDate(date)}`
  // At the bottom of a dip the line would cross a value above the point.
  const dips = (n: number) => {
    const around = [values[n - 1], values[n + 1]].filter(other => other !== undefined)
    return around.length > 0 && around.every(other => other.value > values[n].value)
  }

  return (
    // Above the link that covers the section.
    <div className="relative z-10 flex h-full max-h-[130px] min-w-0 touch-pan-y flex-col text-xs/4" {...frame}>
      {/* Room for a value above the highest and below the lowest point. */}
      <div aria-hidden="true" className="relative mb-6 mt-6 min-h-0 flex-1">
        <svg
          viewBox="0 0 100 100"
          preserveAspectRatio="none"
          className="absolute inset-0 h-full w-full overflow-visible"
        >
          {values.slice(1).map(({ i, value }, n) => {
            const before = values[n]
            return (
              <path
                key={i}
                d={`M${x(before.i)} ${y(before.value)}L${x(i)} ${y(value)}`}
                strokeWidth={2}
                strokeLinecap="round"
                strokeDasharray={i - before.i > 1 ? '1 5' : undefined}
                vectorEffect="non-scaling-stroke"
                className="stroke-neutral-400 dark:stroke-neutral-500"
              />
            )
          })}
        </svg>
        {values.map(({ i, value }) => (
          <span
            key={i}
            style={{ left: `${x(i)}%`, top: `${y(value)}%` }}
            className={cn(
              'absolute -translate-x-1/2 -translate-y-1/2 rounded-full ring-[2.5px] ring-white dark:ring-neutral-950',
              i === point?.i
                ? 'size-3 bg-accent-DEFAULT'
                : i === last.i
                  ? 'size-3 bg-neutral-900 dark:bg-neutral-100'
                  : 'size-2.5 bg-neutral-400 dark:bg-neutral-500',
            )}
          />
        ))}
        {values.map(({ i, value }, n) => (
          <span
            key={i}
            style={{ left: `${x(i)}%`, top: `${y(value)}%` }}
            className={cn(
              'absolute -translate-x-1/2 tabular-nums',
              dips(n) ? 'translate-y-[7px]' : '-translate-y-[calc(100%+7px)]',
              // The label of the point says it.
              i === point?.i && 'invisible',
              i === last.i
                ? 'text-[13px]/4 font-semibold text-neutral-900 dark:text-neutral-100'
                : 'text-neutral-600 dark:text-neutral-400',
            )}
          >
            {fmtNumber(Math.round(value))}
          </span>
        ))}
        {point && <PointLabel text={text(point)} x={`${x(point.i)}%`} y={`${y(point.value)}%`} edge="3.5rem" />}
      </div>
      <ol className="flex text-center text-neutral-600 dark:text-neutral-400">
        {days.map(({ date, rmssd_ms }, i) => (
          <li
            key={date}
            className={cn('flex-1', i === last.i && 'font-semibold text-neutral-900 dark:text-neutral-100')}
          >
            {weekday(date)}
            <span className="sr-only">{rmssd_ms === null ? ' –' : ` ${ms(rmssd_ms)}`}</span>
          </li>
        ))}
      </ol>
      <div
        {...slider}
        aria-label={t('dashboardPage.hrvCurve')}
        aria-valuetext={text(point ?? values[0])}
        className={cn(SLIDER_CLASS, 'top-0 rounded')}
      />
    </div>
  )
}
