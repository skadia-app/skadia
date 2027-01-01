import { useId, useMemo, useState, type ReactNode } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { ChevronRight } from 'lucide-react'
import { compareGarmin, selectGarminActivities, type GarminComparison, type GarminEntry } from '@/api/garminConnection'
import { ModalHeader } from '@/components/ui/ModalHeader'
import { ModalShell } from '@/components/ui/ModalShell'
import { Spinner } from '@/components/ui/Spinner'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { isEncryptionMissing } from '@/lib/encryptionMissing'
import { fmtDateTimeMedium, fmtDuration, fmtNumber } from '@/lib/format'
import { sportLabel } from '@/lib/sportTaxonomy'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { cn } from '@/lib/utils'
import { useUser } from '@/providers/UserProvider'
import { garminErrorCode, garminErrorLabel, garminProblemLabel, garminSinceLabel } from './garminLabels'
import { ERROR, HINT, PRIMARY, SECONDARY } from './styles'
import { storeGarminConnection, useGarminAction } from './useGarminConnection'

/** Whether to import an entry, for those that the account decided about. */
export type GarminDecisions = ReadonlyMap<number, boolean>

interface Props {
  decisions: GarminDecisions
  onDecide: (decisions: GarminDecisions) => void
  onNewKey: () => void
  onClose: () => void
}

const KEY_ERRORS = ['garmin_key_rejected', 'garmin_key_unreadable']

/** Shows what Garmin has and Skadia does not, and lets the account leave entries out. */
export function GarminSelectionDialog({ decisions, onDecide, onNewKey, onClose }: Props) {
  const { t } = useTranslation()
  const { timezone } = useUser()
  const client = useQueryClient()
  const titleId = useId()
  const [saving, setSaving] = useState(false)
  const close = () => {
    if (!saving) onClose()
  }
  // Read anew every time the dialog opens; the list is stored nowhere.
  const comparison = useQuery({
    queryKey: ['garmin-comparison'],
    queryFn: async () => {
      const found = await compareGarmin()
      storeGarminConnection(client, found.connection)
      return found
    },
    gcTime: 0,
    staleTime: Infinity,
    retry: false,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
  })

  const keyFails = KEY_ERRORS.includes(garminErrorCode(comparison.error) ?? '')

  return (
    <ModalShell
      onClose={close}
      maxWidth="max-w-2xl"
      className="flex max-h-[calc(100dvh-2rem)] w-[calc(100%-1rem)] flex-col gap-4 p-4 sm:w-[calc(100%-2rem)] sm:p-6"
      ariaLabelledBy={titleId}
    >
      <ModalHeader titleId={titleId} onClose={close}>
        {t('garminConnection.selection.title')}
      </ModalHeader>
      {comparison.isFetching ? (
        <p role="status" className="flex items-center gap-2 text-sm text-neutral-600 dark:text-neutral-400">
          <Spinner />
          {t('garminConnection.selection.reading')}
        </p>
      ) : comparison.error ? (
        <>
          <p role="alert" className={ERROR}>
            {isEncryptionMissing(comparison.error)
              ? garminProblemLabel('no_encryption_key', t)
              : garminErrorLabel(comparison.error, t, timezone)}
          </p>
          <div className="flex flex-wrap justify-end gap-2">
            <button type="button" onClick={() => void comparison.refetch()} className={keyFails ? SECONDARY : PRIMARY}>
              {t('common.retry')}
            </button>
            {keyFails && (
              <button type="button" onClick={onNewKey} className={PRIMARY}>
                {t('garminConnection.key.replace')}
              </button>
            )}
          </div>
        </>
      ) : (
        comparison.data && (
          <Selection
            found={comparison.data}
            decisions={decisions}
            onDecide={onDecide}
            onSaving={setSaving}
            onReload={() => void comparison.refetch()}
            onClose={onClose}
          />
        )
      )}
    </ModalShell>
  )
}

function Selection({
  found,
  decisions,
  onDecide,
  onSaving,
  onReload,
  onClose,
}: {
  found: GarminComparison
  decisions: GarminDecisions
  onDecide: (decisions: GarminDecisions) => void
  onSaving: (saving: boolean) => void
  onReload: () => void
  onClose: () => void
}) {
  const { t } = useTranslation()
  const { timezone } = useUser()
  const failed = useMemo(() => new Set(found.failed.map(e => e.garmin_activity_id)), [found])
  const open = useMemo(() => newestFirst([...found.missing, ...found.failed]), [found])
  const skipped = useMemo(() => newestFirst(found.skipped), [found])
  const leftOut = useMemo(() => new Set(found.skipped.map(e => e.garmin_activity_id)), [found])
  const save = useGarminAction(selectGarminActivities)

  // What is missing is to be imported, and what was left out stays out, unless the account decided otherwise.
  const chosen = useMemo(() => {
    const ids = (entries: readonly GarminEntry[], unlessDecided: boolean) =>
      entries.map(e => e.garmin_activity_id).filter(id => decisions.get(id) ?? unlessDecided)
    return new Set([...ids(open, true), ...ids(skipped, false)])
  }, [open, skipped, decisions])
  const skip = open.map(e => e.garmin_activity_id).filter(id => !chosen.has(id))
  // Failed ones have to be named too, or they would wait for their next attempt.
  const load = [...found.failed, ...skipped].map(e => e.garmin_activity_id).filter(id => chosen.has(id))
  const choose = (entries: readonly GarminEntry[], on: boolean) => {
    const next = new Map(decisions)
    for (const entry of entries) {
      const id = entry.garmin_activity_id
      // What is so anyway is no decision: the entry can be in the other list next time.
      if (on !== leftOut.has(id)) next.delete(id)
      else next.set(id, on)
    }
    onDecide(next)
  }
  const discard = () => {
    onDecide(new Map())
    onClose()
  }
  const confirm = () => {
    onSaving(true)
    save.mutate(
      { connection_id: found.connection.id, since: found.since, skip, load },
      {
        onSuccess: () => {
          onDecide(new Map())
          onClose()
        },
        onSettled: () => onSaving(false),
      },
    )
  }
  const nothingToDecide = open.length + skipped.length === 0
  const outdated = garminErrorCode(save.error) === 'garmin_selection_outdated'

  return (
    <>
      <div className="space-y-1 text-sm text-neutral-600 dark:text-neutral-400">
        <p>
          {garminSinceLabel(found.since, t)} ·{' '}
          {t('garminConnection.selection.present', { count: found.present, number: fmtNumber(found.present) })}
        </p>
        <p>{t(open.length > 0 ? 'garminConnection.selection.explanation' : 'garminConnection.selection.complete')}</p>
      </div>

      {!nothingToDecide && (
        <div className="min-h-0 flex-1 overflow-y-auto">
          {/* What is being saved does not change any more. */}
          <fieldset disabled={save.isPending} className="min-w-0 space-y-4">
            {open.length > 0 && (
              <EntryList
                title={t('garminConnection.selection.missing')}
                entries={open}
                chosen={chosen}
                failed={failed}
                onChoose={choose}
              />
            )}
            {skipped.length > 0 && (
              <Collapsible
                title={t('garminConnection.selection.skipped', { number: fmtNumber(skipped.length) })}
                initiallyOpen={false}
              >
                <p className={cn(HINT, 'px-1 pb-2')}>{t('garminConnection.selection.skippedHint')}</p>
                <EntryList
                  title={t('garminConnection.selection.all')}
                  entries={skipped}
                  chosen={chosen}
                  onChoose={choose}
                />
              </Collapsible>
            )}
          </fieldset>
        </div>
      )}

      {save.error && (
        <p role="alert" className={ERROR}>
          {garminErrorLabel(save.error, t, timezone)}
        </p>
      )}

      <div className="flex flex-wrap items-center justify-end gap-2">
        {!nothingToDecide && (
          <p aria-live="polite" className="mr-auto text-sm text-neutral-600 tabular-nums dark:text-neutral-400">
            {t('garminConnection.selection.result', {
              load: fmtNumber(chosen.size),
              skip: fmtNumber(skip.length),
            })}
          </p>
        )}
        {nothingToDecide ? (
          <button type="button" onClick={onClose} className={PRIMARY}>
            {t('common.close')}
          </button>
        ) : outdated ? (
          <button
            type="button"
            onClick={() => {
              save.reset()
              onReload()
            }}
            className={PRIMARY}
          >
            {t('garminConnection.selection.reload')}
          </button>
        ) : (
          <>
            <button type="button" disabled={save.isPending} onClick={discard} className={SECONDARY}>
              {t('common.cancel')}
            </button>
            <button
              type="button"
              disabled={save.isPending}
              onClick={confirm}
              className={cn(PRIMARY, 'flex items-center gap-2')}
            >
              {save.isPending && <Spinner />}
              {t('garminConnection.selection.confirm')}
            </button>
          </>
        )}
      </div>
    </>
  )
}

function newestFirst(entries: readonly GarminEntry[]): GarminEntry[] {
  return [...entries].sort((a, b) => b.started_at_local.localeCompare(a.started_at_local))
}

function byYear(entries: readonly GarminEntry[]): [string, GarminEntry[]][] {
  const years = new Map<string, GarminEntry[]>()
  for (const entry of entries) {
    const year = entry.started_at_local.slice(0, 4)
    const list = years.get(year)
    if (list) list.push(entry)
    else years.set(year, [entry])
  }
  return [...years]
}

interface ListProps {
  entries: readonly GarminEntry[]
  chosen: ReadonlySet<number>
  failed?: ReadonlySet<number>
  onChoose: (entries: readonly GarminEntry[], on: boolean) => void
}

/** Entries by year. Only the years that are open are rendered, as there can be thousands. */
function EntryList({ title, entries, chosen, failed, onChoose }: ListProps & { title: string }) {
  const { t } = useTranslation()
  const years = useMemo(() => byYear(entries), [entries])
  return (
    <div className="space-y-2">
      <GroupBox entries={entries} chosen={chosen} onChoose={onChoose}>
        {title}
      </GroupBox>
      {years.map(([year, list], index) => (
        <Collapsible
          key={year}
          title={year}
          before={
            <GroupBox
              label={t('garminConnection.selection.allOf', { year })}
              entries={list}
              chosen={chosen}
              onChoose={onChoose}
            />
          }
          after={t('garminConnection.selection.chosen', {
            chosen: fmtNumber(list.filter(e => chosen.has(e.garmin_activity_id)).length),
            total: fmtNumber(list.length),
          })}
          initiallyOpen={index === 0}
        >
          <ul className="divide-y divide-neutral-100 dark:divide-neutral-800">
            {list.map(entry => (
              <EntryRow
                key={entry.garmin_activity_id}
                entry={entry}
                checked={chosen.has(entry.garmin_activity_id)}
                failed={failed?.has(entry.garmin_activity_id) ?? false}
                onChoose={onChoose}
              />
            ))}
          </ul>
        </Collapsible>
      ))}
    </div>
  )
}

const CHECKBOX =
  'h-4 w-4 shrink-0 cursor-pointer rounded accent-accent-DEFAULT disabled:cursor-default disabled:opacity-50'

/** Chooses all entries at once. The space around the box belongs to it, for fingers. */
function GroupBox({ label, children, entries, chosen, onChoose }: ListProps & { label?: string; children?: string }) {
  const count = entries.filter(e => chosen.has(e.garmin_activity_id)).length
  return (
    <label className="-ml-1 flex w-fit cursor-pointer items-center gap-2 p-2 text-sm font-medium text-neutral-900 dark:text-neutral-100">
      <input
        type="checkbox"
        aria-label={label}
        checked={count === entries.length}
        ref={el => {
          if (el) el.indeterminate = count > 0 && count < entries.length
        }}
        onChange={() => onChoose(entries, count < entries.length)}
        className={CHECKBOX}
      />
      {children}
    </label>
  )
}

function Collapsible({
  title,
  before,
  after,
  initiallyOpen,
  children,
}: {
  title: string
  before?: ReactNode
  after?: string
  initiallyOpen: boolean
  children: ReactNode
}) {
  const [open, setOpen] = useState(initiallyOpen)
  return (
    <div className="rounded-lg border border-neutral-200 dark:border-neutral-800">
      <div className="flex items-center gap-2 px-3">
        {before}
        <button
          type="button"
          aria-expanded={open}
          onClick={() => setOpen(!open)}
          className="flex min-w-0 flex-1 cursor-pointer items-center gap-2 py-2 text-left text-sm font-medium text-neutral-800 dark:text-neutral-200"
        >
          <span>{title}</span>
          {after && (
            <span className="ml-auto text-xs font-normal text-neutral-500 tabular-nums dark:text-neutral-400">
              {after}
            </span>
          )}
          <ChevronRight
            className={cn('h-4 w-4 shrink-0 transition-transform', !after && 'ml-auto', open && 'rotate-90')}
            aria-hidden="true"
          />
        </button>
      </div>
      {open && <div className="border-t border-neutral-200 px-3 py-1 dark:border-neutral-800">{children}</div>}
    </div>
  )
}

function EntryRow({
  entry,
  checked,
  failed,
  onChoose,
}: {
  entry: GarminEntry
  checked: boolean
  failed: boolean
  onChoose: ListProps['onChoose']
}) {
  const { t, i18n } = useTranslation()
  const { formatDistance } = useUnitFormatters()
  const facts = [
    // The time has no zone and is shown as it is.
    entry.started_at_local && fmtDateTimeMedium(`${entry.started_at_local}Z`, 'UTC'),
    entry.sport_type &&
      sportLabel(entry.sport_type, entry.sub_type, { language: supportedLanguageFrom(i18n.language) }),
    entry.elapsed_time_s !== null && fmtDuration(entry.elapsed_time_s, 'hours'),
    entry.distance_m !== null && entry.distance_m > 0 && formatDistance(entry.distance_m),
  ].filter(Boolean)
  return (
    <li className="[contain-intrinsic-size:auto_3.25rem] [content-visibility:auto]">
      <label className="flex cursor-pointer items-center gap-3 py-2">
        <input
          type="checkbox"
          checked={checked}
          onChange={e => onChoose([entry], e.target.checked)}
          className={CHECKBOX}
        />
        <span className="min-w-0 flex-1">
          <span className="block truncate text-sm text-neutral-900 dark:text-neutral-100">
            {entry.name || t('common.untitled')}
          </span>
          <span className={cn(HINT, 'block')}>{facts.join(' · ')}</span>
        </span>
        {failed && (
          <span className="shrink-0 text-xs text-red-700 dark:text-red-400">
            {t('garminConnection.selection.failed')}
          </span>
        )}
      </label>
    </li>
  )
}
