import type { CSSProperties } from 'react'
import { useTranslation } from 'react-i18next'
import type { RecentTraining, TrainingSums } from '@/api/analytics'
import { cn } from '@/lib/utils'
import { MeasureSwitch } from './MeasureSwitch'
import { useMeasureText, type Measure, type Sums } from './measures'
import { todayLabel, weekday } from './relativeDay'
import { Section } from './Section'

export const trainingSums = (sums: TrainingSums): Sums => ({
  time: sums.moving_time_s,
  distance: sums.distance_m,
  ascent: sums.elevation_gain_m,
  descent: sums.elevation_loss_m,
  deducted: sums.lifts_deducted,
})

/** What the last seven days brought, a bar for each day. */
export function TrainingWeek({
  training: { days, total },
  measures,
  measure,
  onMeasure,
  className,
}: {
  training: RecentTraining
  measures: readonly Measure[]
  measure: Measure
  onMeasure: (measure: Measure) => void
  className?: string
}) {
  const { t } = useTranslation()
  const text = useMeasureText()
  const title = t('dashboardPage.training')
  const sums = trainingSums(total)
  const values = days.map(day => trainingSums(day)[measure])
  const most = Math.max(...values)

  return (
    <Section title={title} className={cn('flex flex-col', className)}>
      {total.activities === 0 ? (
        <p className="mt-2 text-[15px] text-neutral-600 dark:text-neutral-400">{t('dashboardPage.noTraining')}</p>
      ) : (
        <>
          <div className="mt-1">
            <MeasureSwitch label={title} measures={measures} chosen={measure} onChoose={onMeasure} sums={sums} />
          </div>
          {/* As high without a value as with bars, so that nothing moves when the measure is switched. */}
          <div className="relative mt-3 flex min-h-[132px] flex-1">
            <ol className="flex min-w-0 flex-1 text-center text-xs/4 text-neutral-600 dark:text-neutral-400">
              {days.map(({ date }, i) => {
                const today = i === days.length - 1
                return (
                  <li key={date} className="flex min-w-0 flex-1 flex-col">
                    <div className="min-h-0 flex-1 border-b border-neutral-200 pt-5 dark:border-neutral-800">
                      {values[i] > 0 && (
                        // At least a visible edge for a very short day.
                        <div
                          className="relative h-full [--bar:max(3px,var(--share))]"
                          style={{ '--share': `${(values[i] / most) * 100}%` } as CSSProperties}
                        >
                          <span aria-hidden="true" className="absolute inset-x-0 bottom-(--bar) pb-1 tabular-nums">
                            {text.short(measure, values[i])}
                          </span>
                          <div className="absolute bottom-0 left-1/2 h-(--bar) w-[56%] max-w-10 -translate-x-1/2 rounded-t bg-accent-DEFAULT" />
                        </div>
                      )}
                    </div>
                    <span className={cn('pt-1.5', today && 'font-semibold text-neutral-900 dark:text-neutral-100')}>
                      {today ? todayLabel(date) : weekday(date)}
                      <span className="sr-only"> {values[i] > 0 ? text.value(measure, values[i]) : '–'}</span>
                    </span>
                  </li>
                )
              })}
            </ol>
            {most === 0 && (
              <p className="absolute inset-x-0 top-0 bottom-6 flex items-center justify-center text-center text-[15px] text-neutral-600 dark:text-neutral-400">
                {t(`dashboardPage.noMeasure.${measure}`)}
              </p>
            )}
          </div>
        </>
      )}
    </Section>
  )
}
