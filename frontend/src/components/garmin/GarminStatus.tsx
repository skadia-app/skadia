import { useTranslation } from 'react-i18next'
import type { TFunction } from 'i18next'
import {
  fetchFromGarmin,
  updateGarminSettings,
  type GarminSettings as GarminChange,
  type GarminConnection,
  type GarminCounts,
  type GarminSince,
} from '@/api/garminConnection'
import { Spinner } from '@/components/ui/Spinner'
import { fmtNumber } from '@/lib/format'
import { cn } from '@/lib/utils'
import { useUser } from '@/providers/UserProvider'
import type { GarminDialog } from './GarminConnectionPanel'
import { garminErrorLabel, garminProblemLabel, garminSinceLabel, garminTime } from './garminLabels'
import { ERROR, HINT, PRIMARY, SECONDARY } from './styles'
import {
  garminFetchDue,
  garminHasWork,
  garminIsActive,
  garminIsThrottled,
  useGarminAction,
} from './useGarminConnection'

interface Props {
  connection: GarminConnection
  running: boolean
  onOpen: (dialog: GarminDialog) => void
}

type State = 'keyNeeded' | 'selectionOpen' | 'paused' | 'blocked' | 'connected'

function stateOf(c: GarminConnection): State {
  if (c.key_needed || c.problem === 'key_unreadable') return 'keyNeeded'
  if (c.paused && garminHasWork(c)) return 'paused'
  if (!c.selection_confirmed) return 'selectionOpen'
  return c.problem === 'no_encryption_key' ? 'blocked' : 'connected'
}

const DOT: Record<State, string> = {
  keyNeeded: 'bg-red-500',
  selectionOpen: 'bg-amber-500',
  paused: 'bg-neutral-400',
  blocked: 'bg-red-500',
  connected: 'bg-green-500',
}

/** Whether the account is connected, and if something keeps it from fetching. */
export function GarminStateLabel({ connection, className }: { connection: GarminConnection; className: string }) {
  const { t } = useTranslation()
  const state = stateOf(connection)
  return (
    <span className={cn('inline-flex items-center gap-2 text-neutral-700 dark:text-neutral-300', className)}>
      <span className={cn('h-2 w-2 shrink-0 rounded-full', DOT[state])} aria-hidden="true" />
      {t(`garminConnection.state.${state}`)}
    </span>
  )
}

/** What the import from Garmin does now, how far it is and what can be done about it. */
export function GarminStatus({ connection: c, running, onOpen }: Props) {
  const { t } = useTranslation()
  const { timezone } = useUser()
  const state = stateOf(c)
  const active = garminIsActive(c)
  // The others have a text of their own.
  const problem = ['key_unreadable', 'throttled', 'other_import'].includes(c.problem ?? '') ? null : c.problem

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-1">
        <h2 className="text-lg font-medium text-neutral-900 dark:text-neutral-100">{t('garminConnection.title')}</h2>
        <GarminStateLabel connection={c} className="text-sm" />
      </div>

      {state === 'keyNeeded' && (
        <Notice urgent>
          {c.key_needed ? t('garminConnection.keyNeeded') : garminProblemLabel('key_unreadable', t)}
        </Notice>
      )}
      {!c.selection_confirmed && state !== 'keyNeeded' && <Notice>{t('garminConnection.selectionOpen')}</Notice>}
      {c.earlier_since && (
        <Notice>{t('garminConnection.earlierOpen', { since: garminSinceLabel(c.earlier_since, t) })}</Notice>
      )}

      {active && problem && <Notice urgent={problem === 'no_encryption_key'}>{garminProblemLabel(problem, t)}</Notice>}

      {c.counts && c.selection_confirmed && <Progress counts={c.counts} since={c.since} />}

      <div className="space-y-1 text-sm text-neutral-600 dark:text-neutral-400">
        {running && (
          <p className="flex items-center gap-2">
            <Spinner className="h-3.5 w-3.5" />
            {t('garminConnection.running')}
          </p>
        )}
        {c.fetched_at && (
          <p>
            {t('garminConnection.lastFetch', { time: garminTime(c.fetched_at, t, timezone) })}
            {c.selection_confirmed &&
              ` · ${t('garminConnection.newActivities', { count: c.new_activities, number: fmtNumber(c.new_activities) })}`}
          </p>
        )}
        {active && !running && <p>{nextFetch(c, t, timezone)}</p>}
        {active && c.problem === 'other_import' && <p>{garminProblemLabel(c.problem, t)}</p>}
        {running && <p className={HINT}>{t(active ? 'garminConnection.cancelHint' : 'garminConnection.finishing')}</p>}
      </div>

      <Actions connection={c} running={running} onOpen={onOpen} />
    </div>
  )
}

function Actions({ connection: c, running, onOpen }: Props) {
  const { t } = useTranslation()
  const { timezone } = useUser()
  const state = stateOf(c)
  const toSelect = !c.selection_confirmed || c.earlier_since !== null
  const fetchNow = useGarminAction(fetchFromGarmin)
  const update = useGarminAction(updateGarminSettings)
  const busy = fetchNow.isPending || update.isPending
  const error = fetchNow.error ?? update.error
  // The error of the action before is over.
  const change = (settings: GarminChange) => {
    fetchNow.reset()
    update.mutate(settings)
  }

  return (
    <>
      {error && (
        <p role="alert" className={ERROR}>
          {garminErrorLabel(error, t, timezone)}
        </p>
      )}

      <div className="flex flex-wrap gap-2">
        {state === 'keyNeeded' && (
          <button type="button" onClick={() => onOpen('key')} className={PRIMARY}>
            {t('garminConnection.key.replace')}
          </button>
        )}
        {toSelect && state !== 'keyNeeded' && (
          <button type="button" onClick={() => onOpen('selection')} className={PRIMARY}>
            {t('garminConnection.openSelection')}
          </button>
        )}
        {state === 'paused' && (
          <button type="button" disabled={busy} onClick={() => change({ paused: false })} className={SECONDARY}>
            {t('garminConnection.resume')}
          </button>
        )}
        {(state === 'connected' || state === 'blocked' || (state === 'selectionOpen' && garminHasWork(c))) && (
          <>
            <button
              type="button"
              disabled={busy || running}
              onClick={() => {
                update.reset()
                fetchNow.mutate()
              }}
              className={toSelect ? SECONDARY : PRIMARY}
            >
              {t('garminConnection.fetchNow')}
            </button>
            <button type="button" disabled={busy} onClick={() => change({ paused: true })} className={SECONDARY}>
              {t('garminConnection.pause')}
            </button>
          </>
        )}
        {c.earlier_since && (
          <button type="button" disabled={busy} onClick={() => change({ since: c.since })} className={SECONDARY}>
            {t('garminConnection.keepSince')}
          </button>
        )}
        {/* A rejection can have been wrong; a list that works takes it back. */}
        {(c.key_needed || ((state === 'connected' || state === 'paused') && !toSelect)) && (
          <button type="button" onClick={() => onOpen('selection')} className={SECONDARY}>
            {t('garminConnection.compare')}
          </button>
        )}
      </div>
    </>
  )
}

function nextFetch(c: GarminConnection, t: TFunction, timezone: string): string {
  if (c.throttled_until && garminIsThrottled(c))
    return t('garminConnection.throttled', { time: garminTime(c.throttled_until, t, timezone) })
  if (!c.next_fetch_at) return t('garminConnection.onRequest')
  if (garminFetchDue(c)) return t('garminConnection.startsSoon')
  return t('garminConnection.nextFetch', { time: garminTime(c.next_fetch_at, t, timezone) })
}

function Notice({ urgent = false, children }: { urgent?: boolean; children: string }) {
  return (
    <p
      className={
        urgent
          ? ERROR
          : 'rounded-lg border border-amber-200 bg-amber-50 px-3 py-2 text-sm text-amber-800 dark:border-amber-800 dark:bg-amber-950/30 dark:text-amber-200'
      }
    >
      {children}
    </p>
  )
}

function Progress({ counts, since }: { counts: GarminCounts; since: GarminSince }) {
  const { t } = useTranslation()
  const total = counts.present + counts.missing + counts.failed
  const period = garminSinceLabel(since, t)
  const label = t('garminConnection.progress', { present: fmtNumber(counts.present), total: fmtNumber(total) })
  const rest = [
    counts.missing > 0 && t('garminConnection.missing', { count: counts.missing, number: fmtNumber(counts.missing) }),
    counts.failed > 0 && t('garminConnection.failed', { count: counts.failed, number: fmtNumber(counts.failed) }),
    counts.skipped > 0 && t('garminConnection.skipped', { count: counts.skipped, number: fmtNumber(counts.skipped) }),
  ].filter(Boolean)
  return (
    <div className="space-y-1.5">
      <div className="flex flex-wrap items-baseline justify-between gap-x-4">
        <p className="text-sm font-medium text-neutral-800 tabular-nums dark:text-neutral-200">
          {total > 0 ? label : t('garminConnection.noneInRange')}
        </p>
        <p className={HINT}>{period}</p>
      </div>
      {total > 0 && (
        <div
          role="progressbar"
          aria-label={label}
          aria-valuemin={0}
          aria-valuemax={total}
          aria-valuenow={counts.present}
          className="h-2 overflow-hidden rounded-full bg-neutral-200 dark:bg-neutral-700"
        >
          <div
            className="h-full rounded-full bg-accent-DEFAULT transition-[width]"
            style={{ width: `${(counts.present / total) * 100}%` }}
          />
        </div>
      )}
      {rest.length > 0 && (
        <p className="text-sm text-neutral-600 tabular-nums dark:text-neutral-400">{rest.join(' · ')}</p>
      )}
    </div>
  )
}
