import { useId } from 'react'
import { useTranslation } from 'react-i18next'
import type { TFunction } from 'i18next'
import {
  updateGarminSettings,
  type GarminConnection,
  type GarminHealth,
  type GarminHealthKind,
} from '@/api/garminConnection'
import { SwitchRow } from '@/components/ui/SwitchRow'
import { fmtNumber } from '@/lib/format'
import { useUser } from '@/providers/UserProvider'
import { garminDay, garminErrorLabel, garminHealthProblemLabel, garminMonth, garminTime } from './garminLabels'
import { ERROR, HINT, SECONDARY } from './styles'
import { garminIsActive, garminIsThrottled, useGarminAction } from './useGarminConnection'

// Their history covers only days that the list of daily values names.
const NEEDS_DAILY: ReadonlySet<GarminHealthKind> = new Set(['sleep', 'hrv', 'fitness_age'])

/** The problem to name with a kind. A break that holds up everything stands with the connection. */
function problemOf(health: GarminHealth, c: GarminConnection): string | null {
  // The daily values are also read for the other kinds, and can hold them up while they are off.
  const read = health.enabled || (health.kind === 'daily' && c.health.some(h => h.enabled && NEEDS_DAILY.has(h.kind)))
  if (!read || (health.problem === 'throttled' && garminIsThrottled(c))) return null
  return health.problem
}

/** Whether something keeps the history of a kind from being read now. */
function isHeldUp(health: GarminHealth, c: GarminConnection): boolean {
  const stopped =
    !garminIsActive(c) ||
    garminIsThrottled(c) ||
    ['key_unreadable', 'no_encryption_key', 'other_import'].includes(c.problem ?? '')
  const daily = c.health.find(h => h.kind === 'daily')
  return (
    stopped ||
    health.problem !== null ||
    (NEEDS_DAILY.has(health.kind) && daily !== undefined && daily.problem !== null && !daily.complete)
  )
}

function progressLabel(health: GarminHealth, c: GarminConnection, t: TFunction): string {
  if (health.complete)
    return health.since
      ? t('garminConnection.health.completeSince', { date: garminDay(health.since) })
      : t('garminConnection.health.noValues')
  if (!health.read_back_to) return t('garminConnection.health.nothingYet')
  return t(isHeldUp(health, c) ? 'garminConnection.health.incompleteTo' : 'garminConnection.health.readingTo', {
    month: garminMonth(health.read_back_to),
  })
}

/** How far a kind is, and on lines of their own what went wrong and what is left out. */
function Details({ health, connection: c }: { health: GarminHealth; connection: GarminConnection }) {
  const { t } = useTranslation()
  const { timezone } = useUser()
  const problem = problemOf(health, c)
  const retryAt = garminIsActive(c) && health.retry_at && Date.parse(health.retry_at) > Date.now() && health.retry_at
  return (
    <>
      {health.enabled && <span className="block">{progressLabel(health, c, t)}</span>}{' '}
      {problem && (
        <span className="block text-amber-700 dark:text-amber-300">
          {garminHealthProblemLabel(problem, t)}
          {retryAt && ` ${t('garminConnection.nextAttempt', { time: garminTime(retryAt, t, timezone) })}`}
        </span>
      )}{' '}
      {health.enabled && health.skipped > 0 && (
        <span className="block">
          {t('garminConnection.health.skipped', { count: health.skipped, number: fmtNumber(health.skipped) })}
        </span>
      )}
    </>
  )
}

/** Which health values to fetch, and how far each kind is. */
export function GarminHealthSettings({ connection: c }: { connection: GarminConnection }) {
  const { t } = useTranslation()
  const { timezone } = useUser()
  const titleId = useId()
  const save = useGarminAction(updateGarminSettings)
  // The switches stay usable while one is saved, and show what was chosen.
  const chosen = save.isPending ? save.variables.health : undefined

  return (
    <section aria-labelledby={titleId} className="space-y-3 border-t border-neutral-200 pt-5 dark:border-neutral-800">
      <div>
        <h3 id={titleId} className="text-sm font-medium text-neutral-900 dark:text-neutral-100">
          {t('garminConnection.health.title')}
        </h3>
        <p className={`${HINT} mt-0.5`}>{t('garminConnection.health.hint')}</p>
      </div>

      {c.health.every(health => !health.enabled) && (
        <button
          type="button"
          disabled={save.isPending}
          onClick={() => save.mutate({ health: Object.fromEntries(c.health.map(({ kind }) => [kind, true])) })}
          className={SECONDARY}
        >
          {t('garminConnection.health.fetchAll')}
        </button>
      )}

      <div className="divide-y divide-neutral-100 dark:divide-neutral-800/80">
        {c.health.map(health => (
          <SwitchRow
            key={health.kind}
            label={t(`garminConnection.health.kinds.${health.kind}`)}
            description={<Details health={health} connection={c} />}
            checked={chosen?.[health.kind] ?? health.enabled}
            onChange={enabled => save.mutate({ health: { [health.kind]: enabled } })}
            className="py-2.5"
          />
        ))}
      </div>

      {save.error && (
        <p role="alert" className={ERROR}>
          {garminErrorLabel(save.error, t, timezone)}
        </p>
      )}

      <p className={HINT}>{t('garminConnection.health.archiveOnly')}</p>
    </section>
  )
}
