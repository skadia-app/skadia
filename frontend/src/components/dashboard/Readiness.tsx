import { useTranslation } from 'react-i18next'
import type { ReadinessFactor, ReadinessLevel } from '@/api/analytics'
import { fmtNumber } from '@/lib/format'
import { cn } from '@/lib/utils'
import { Gauge, type Tone } from './Gauge'
import { HEALTH_BODY } from './healthLayout'
import { Section } from './Section'
import { SectionError } from './SectionError'
import type { ReadinessToday } from './useReadinessToday'

const LEVELS: { level: ReadinessLevel; share: number; tone: Tone }[] = [
  { level: 'critical', share: 1, tone: 'bad' },
  { level: 'low', share: 1, tone: 'bad' },
  { level: 'moderate', share: 1, tone: 'medium' },
  { level: 'good', share: 1, tone: 'good' },
  { level: 'optimal', share: 1, tone: 'good' },
]
const FACTORS = { sleep: 'sleep', hrv_status: 'hrv', training_load: 'load', recovery_time: 'recovery' } as const

/** The readiness of today on its scale, and what it consists of. */
export function Readiness({ readiness, className }: { readiness: ReadinessToday; className?: string }) {
  const { t } = useTranslation()
  const title = t('analyticsReadiness.title')

  if (readiness.state === 'error') {
    return (
      <Section title={title} className={className}>
        <div className="mt-2">
          <SectionError message={t('dashboardPage.errors.readiness')} onRetry={readiness.retry} />
        </div>
      </Section>
    )
  }
  if (readiness.state !== 'value') {
    return (
      <Section title={title} to="/analytics/insights" className={className}>
        <p className="mt-2 text-[15px] text-neutral-600 dark:text-neutral-400">
          {t(readiness.state === 'calculating' ? 'dashboardPage.calculating' : 'dashboardPage.noValueToday')}
        </p>
      </Section>
    )
  }

  const { score, level, factors } = readiness
  const present = LEVELS.findIndex(entry => entry.level === level)
  return (
    <Section title={title} to="/analytics/insights" className={className}>
      <div className={HEALTH_BODY}>
        <Gauge
          levels={LEVELS}
          present={present}
          position={score / 20 - present}
          value={fmtNumber(Math.round(score))}
          word={t(`analyticsReadiness.levels.${level}`)}
        />
        <dl className="grid h-full max-h-32 grid-cols-[auto_minmax(0,1fr)_1.75rem] content-evenly items-center gap-x-3 self-center text-[15px]/6">
          {(Object.keys(FACTORS) as (keyof typeof FACTORS)[]).map(key => {
            const factor = factors.find(entry => entry.key === key)
            return factor && !factor.missing && factor.value !== null ? (
              <Factor key={key} label={t(`dashboardPage.factors.${FACTORS[key]}`)} value={factor.value} />
            ) : null
          })}
        </dl>
      </div>
    </Section>
  )
}

function Factor({ label, value }: { label: string; value: NonNullable<ReadinessFactor['value']> }) {
  const shown = Math.round(Math.min(100, Math.max(0, value)))
  return (
    <div className="contents">
      <dt className="text-neutral-900 dark:text-neutral-100">{label}</dt>
      <dd aria-hidden="true" className="h-2 overflow-hidden rounded-full bg-neutral-200 dark:bg-neutral-800">
        <div
          style={{ width: `${shown}%` }}
          className={cn(
            'h-full rounded-full',
            shown < 40
              ? 'bg-red-600 dark:bg-red-400'
              : shown < 60
                ? 'bg-yellow-500 dark:bg-amber-400'
                : 'bg-neutral-500 dark:bg-neutral-400',
          )}
        />
      </dd>
      <dd className="text-right tabular-nums text-neutral-600 dark:text-neutral-400">{fmtNumber(shown)}</dd>
    </div>
  )
}
