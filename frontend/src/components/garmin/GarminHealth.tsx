import { Fragment, useId } from 'react'
import { Link } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import type { TFunction } from 'i18next'
import {
  updateGarminSettings,
  type GarminConnection,
  type GarminCurve,
  type GarminHealth,
  type GarminProgress,
} from '@/api/garminConnection'
import { SwitchRow } from '@/components/ui/SwitchRow'
import { fmtNumber, formatList } from '@/lib/format'
import { useUser } from '@/providers/UserProvider'
import { garminDay, garminErrorLabel, garminHealthProblemLabel, garminMonth, garminTime } from './garminLabels'
import { ERROR, HINT, LINK, SECONDARY } from './styles'
import { garminIsActive, garminIsThrottled, useGarminAction } from './useGarminConnection'

/** What is read on its own: the curves of a kind, or the kind itself. */
function partsOf(health: GarminHealth): GarminProgress[] {
  return health.parts ?? [health]
}

/** The problem to name. A break that holds up everything stands with the connection. */
function problemOf(progress: GarminProgress, c: GarminConnection): string | null {
  return progress.problem === 'throttled' && garminIsThrottled(c) ? null : progress.problem
}

/** Whether nothing is fetched until the user or an administrator steps in. */
function isStopped(c: GarminConnection): boolean {
  return !garminIsActive(c) || c.problem === 'key_unreadable' || c.problem === 'no_encryption_key'
}

/** Whether something keeps the history from being read now. */
function isHeldUp(progress: GarminProgress, c: GarminConnection): boolean {
  return isStopped(c) || garminIsThrottled(c) || c.problem === 'other_import' || progress.problem !== null
}

function progressLabel(progress: GarminProgress, c: GarminConnection, t: TFunction): string {
  if (progress.complete)
    return progress.since
      ? t('garminConnection.health.completeSince', { date: garminDay(progress.since) })
      : t('garminConnection.health.noValues')
  if (!progress.read_back_to) return t('garminConnection.health.nothingYet')
  return t(isHeldUp(progress, c) ? 'garminConnection.health.incompleteTo' : 'garminConnection.health.readingTo', {
    month: garminMonth(progress.read_back_to),
  })
}

/** How far the curves are, those in the same state on one line. Curves without any value are left out. */
function curveLines(curves: GarminCurve[], c: GarminConnection, t: TFunction): string[] {
  const shown = curves.filter(curve => !curve.complete || curve.since)
  // Nothing to tell apart yet.
  if (shown.every(curve => !curve.complete && !curve.read_back_to)) return [progressLabel(shown[0] ?? curves[0], c, t)]

  const complete: string[] = []
  const unread: string[] = []
  const reading: string[] = []
  const heldUp: string[] = []
  for (const progress of shown) {
    const curve = t(`garminConnection.health.curves.names.${progress.kind}`)
    if (progress.complete && progress.since)
      complete.push(t('garminConnection.health.curves.since', { curve, date: garminDay(progress.since) }))
    else if (!progress.read_back_to) unread.push(t('garminConnection.health.curves.notReadYet', { curve }))
    else
      (isHeldUp(progress, c) ? heldUp : reading).push(
        t('garminConnection.health.curves.readTo', { curve, month: garminMonth(progress.read_back_to) }),
      )
  }
  const lines: string[] = []
  if (complete.length > 0) lines.push(formatList([...complete, ...unread]))
  if (reading.length > 0) lines.push(t('garminConnection.health.curves.reading', { curves: formatList(reading) }))
  if (heldUp.length > 0) lines.push(t('garminConnection.health.curves.incomplete', { curves: formatList(heldUp) }))
  if (complete.length === 0 && unread.length > 0) lines.push(formatList(unread))
  return lines
}

/** A problem and its next attempt. Curves with the same problem share a line, which names them unless it is all. */
function problemLines(health: GarminHealth, c: GarminConnection, t: TFunction, timezone: string): string[] {
  const parts = partsOf(health)
  const problems = new Set(parts.map(part => problemOf(part, c)).filter(problem => problem !== null))
  return [...problems].map(problem => {
    const affected = parts.filter(part => part.problem === problem)
    const [retryAt] = affected
      .flatMap(part => part.retry_at ?? [])
      .filter(at => garminIsActive(c) && Date.parse(at) > Date.now())
      .sort((a, b) => Date.parse(a) - Date.parse(b))
    const label = garminHealthProblemLabel(problem, t)
    const reason = retryAt
      ? `${label} ${t('garminConnection.nextAttempt', { time: garminTime(retryAt, t, timezone) })}`
      : label
    if (affected.length === parts.length) return reason
    const curves = (health.parts ?? [])
      .filter(part => part.problem === problem)
      .map(({ kind }) => t(`garminConnection.health.curves.names.${kind}`))
    return t('garminConnection.health.curves.problem', { curves: formatList(curves), reason })
  })
}

/** How far a kind is, and on lines of their own what went wrong and what is left out. */
function Details({ health, connection: c }: { health: GarminHealth; connection: GarminConnection }) {
  const { t } = useTranslation()
  const { timezone } = useUser()
  if (!health.enabled) return null

  const progress = health.parts ? curveLines(health.parts, c, t) : [progressLabel(health, c, t)]
  const notes: string[] = []
  // Garmin keeps the pulse for a few months only, so its end is not the first one that was measured.
  if (health.parts?.some(part => part.kind === 'heart_rate' && part.complete))
    notes.push(t('garminConnection.health.curves.older'))
  if (health.skipped > 0)
    notes.push(t('garminConnection.health.skipped', { count: health.skipped, number: fmtNumber(health.skipped) }))

  // The names of curves are written as within a sentence.
  const line = 'block first-letter:uppercase'
  return (
    <>
      {progress.map(text => (
        <Fragment key={text}>
          <span className={line}>{text}</span>{' '}
        </Fragment>
      ))}
      {problemLines(health, c, t, timezone).map(text => (
        <Fragment key={text}>
          <span className={`${line} text-amber-700 dark:text-amber-300`}>{text}</span>{' '}
        </Fragment>
      ))}
      {notes.length > 0 && <span className="block">{notes.join(' ')}</span>}
    </>
  )
}

/** All kinds in one line, with the way to their switches. */
export function GarminHealthOverview({ connection: c }: { connection: GarminConnection }) {
  const { t } = useTranslation()
  const enabled = c.health.filter(health => health.enabled)
  const problems = enabled.filter(health => partsOf(health).some(part => problemOf(part, c))).length
  const open = enabled.flatMap(partsOf).filter(part => !part.complete)

  function state(): string {
    if (enabled.length === 0) return t('garminConnection.health.overview.off')
    if (isStopped(c)) return t('garminConnection.health.overview.stopped')
    if (problems > 0)
      return t('garminConnection.health.overview.problems', { count: problems, number: fmtNumber(problems) })
    if (open.length === 0) return t('garminConnection.health.overview.current')
    return t(`garminConnection.health.overview.${open.some(part => !isHeldUp(part, c)) ? 'reading' : 'incomplete'}`)
  }

  if (c.health.length === 0) return null
  return (
    <p className="flex flex-wrap gap-x-3 gap-y-1 text-sm text-neutral-600 dark:text-neutral-400">
      {state()}
      <Link to="/settings?tab=import" className={LINK}>
        {t(`garminConnection.health.overview.${enabled.length === 0 ? 'turnOn' : 'show'}`)}
      </Link>
    </p>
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

  if (c.health.length === 0) return null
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
