import { useId, useState } from 'react'
import { createPortal } from 'react-dom'
import { useTranslation } from 'react-i18next'
import { CalendarDays, History, RotateCcw } from 'lucide-react'
import { type WorkshopPreset, type WorkshopSelection, validWorkshopDates, workshopPresets } from './selection'
import { isWorkshopDay, workshopDay, formatLocalDay, partDate } from './dates'
import { linkButtonClass, inputClass, primaryClass, secondaryClass } from './controls'
import { WorkshopDialog } from './WorkshopDialog'

function displayDate(value: string, language: string, zone: string) {
  return (
    formatLocalDay(value, language) ??
    (Number.isFinite(Date.parse(value)) ? partDate(value, zone, language, true) : undefined)
  )
}

/** What the usage period changes on the page it stands on. */
type PeriodScope = 'equipment' | 'list' | 'parts' | 'care' | 'history'

/** The period of the usage it stands beside. Maintenance always follows today. */
export function UsagePeriod({
  state,
  zone = 'UTC',
  scope,
  noActivities,
}: {
  state: WorkshopSelection
  zone?: string
  /** Names the numbers the period changes; left out where they stand right below it. */
  scope?: PeriodScope
  /** The selected range contains no activities. */
  noActivities?: boolean
}) {
  const { t, i18n } = useTranslation()
  const { selection, rangeValid } = state
  const [editing, setEditing] = useState(false)
  const from = selection.from && rangeValid && displayDate(selection.from, i18n.language, zone)
  const through = selection.through && rangeValid && displayDate(selection.through, i18n.language, zone)

  function selectPreset(preset: WorkshopPreset) {
    if (preset === 'custom') setEditing(true)
    else state.setRange(preset)
  }

  return (
    <div className="space-y-1">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
        <label className="flex items-center gap-2 text-sm font-medium">
          <CalendarDays className="size-4 shrink-0 text-neutral-500" aria-hidden="true" />
          <span className="whitespace-nowrap">{t('workshop.range.usage')}</span>
          <select
            className={`${inputClass} max-w-48`}
            value={selection.preset}
            onChange={event => selectPreset(event.target.value as WorkshopPreset)}
          >
            {workshopPresets.map(preset => (
              <option key={preset} value={preset}>
                {t(`workshop.range.presets.${preset}`)}
              </option>
            ))}
          </select>
        </label>
        {selection.preset === 'custom' && (
          <button type="button" className={linkButtonClass} onClick={() => setEditing(true)}>
            {from && through ? t('workshop.range.dateSpan', { from, through }) : t('workshop.range.editDates')}
          </button>
        )}
        {selection.preset !== 'all' && (
          <button
            type="button"
            className={linkButtonClass}
            aria-label={t('workshop.range.reset')}
            onClick={() => state.setRange('all')}
          >
            <RotateCcw className="size-3.5" aria-hidden="true" />
            {t('workshop.range.resetShort')}
          </button>
        )}
      </div>
      {scope && <p className="text-xs text-neutral-600 dark:text-neutral-400">{t(`workshop.range.scope.${scope}`)}</p>}
      {noActivities && (
        <p role="status" className="text-xs text-neutral-600 dark:text-neutral-400">
          {t(selection.preset === 'all' ? 'workshop.range.noActivitiesYet' : 'workshop.range.noActivities')}
        </p>
      )}
      {!rangeValid && (
        <p role="alert" className="text-sm text-rose-700 dark:text-rose-300">
          {t('workshop.range.invalidRange')}
        </p>
      )}
      {editing &&
        createPortal(
          <WorkshopDateDialog kind="custom" state={state} zone={zone} onClose={() => setEditing(false)} />,
          document.body,
        )}
    </div>
  )
}

/** The page shows a past day, or the address asks for a day that cannot be shown. */
export function showsReferenceDate(state: WorkshopSelection) {
  return state.historical || !state.asOfValid
}

/**
 * The day whose equipment the page shows. It is chosen in the history; every other page names it while it applies and
 * leads back to today.
 */
export function ReferenceDate({
  state,
  zone = 'UTC',
  snapshotAt,
  activityTitle,
}: {
  state: WorkshopSelection
  zone?: string
  snapshotAt?: string
  /** Title of the activity whose start the equipment is shown at. */
  activityTitle?: string
}) {
  const { t, i18n } = useTranslation()
  const { selection, asOfValid } = state
  const [editing, setEditing] = useState(false)
  const date = selection.asOf && asOfValid && displayDate(selection.asOf, i18n.language, zone)
  const snapshot = selection.activity ? snapshotAt : asOfValid ? selection.asOf : undefined

  return (
    <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
      <button type="button" className={linkButtonClass} onClick={() => setEditing(true)}>
        <History className="size-4 shrink-0" aria-hidden="true" />
        <span className="min-w-0 text-start wrap-anywhere">
          {selection.activity
            ? activityTitle && snapshotAt && Number.isFinite(new Date(snapshotAt).getTime())
              ? t('workshop.range.activityStartNamed', {
                  title: activityTitle,
                  date: partDate(snapshotAt, zone, i18n.language),
                })
              : t('workshop.range.activityStart')
            : date
              ? t('workshop.range.equipmentOn', { date })
              : t('workshop.range.equipmentDate')}
        </span>
      </button>
      {(selection.activity || selection.asOf) && (
        <button type="button" className={linkButtonClass} onClick={() => state.setAsOf()}>
          <RotateCcw className="size-3.5" aria-hidden="true" />
          {t('workshop.range.currentEquipment')}
        </button>
      )}
      {!asOfValid && (
        <p role="alert" className="basis-full text-sm text-rose-700 dark:text-rose-300">
          {t('workshop.range.invalidSnapshot')}
        </p>
      )}
      {editing &&
        createPortal(
          <WorkshopDateDialog
            kind="snapshot"
            state={state}
            zone={zone}
            snapshot={snapshot}
            onClose={() => setEditing(false)}
          />,
          document.body,
        )}
    </div>
  )
}

function WorkshopDateDialog({
  kind,
  state,
  zone,
  snapshot,
  onClose,
}: {
  kind: 'custom' | 'snapshot'
  state: WorkshopSelection
  zone: string
  snapshot?: string
  onClose: () => void
}) {
  const { t } = useTranslation()
  const errorId = useId()
  const [from, setFrom] = useState(state.selection.from ?? '')
  const [through, setThrough] = useState(state.selection.through ?? '')
  const [asOf, setAsOf] = useState(() => {
    if (!snapshot) return state.today
    if (isWorkshopDay(snapshot)) return snapshot
    const instant = new Date(snapshot)
    return Number.isFinite(instant.getTime()) ? workshopDay(zone, instant) : state.today
  })
  const [submitted, setSubmitted] = useState(false)
  const custom = kind === 'custom'
  const valid = custom ? validWorkshopDates(from, through) : isWorkshopDay(asOf) && asOf <= state.today
  const invalid = submitted && !valid

  return (
    <WorkshopDialog title={t(custom ? 'workshop.range.editDates' : 'workshop.range.equipmentDate')} onClose={onClose}>
      <form
        className="space-y-4"
        noValidate
        onSubmit={event => {
          event.preventDefault()
          setSubmitted(true)
          if (!valid) return
          if (custom) state.setRange('custom', from, through)
          else state.setAsOf(asOf)
          onClose()
        }}
      >
        {custom ? (
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <label className="grid gap-1 text-sm font-medium">
              {t('workshop.range.from')}
              <input
                className={inputClass}
                type="date"
                value={from}
                required
                aria-invalid={invalid}
                aria-describedby={invalid ? errorId : undefined}
                onChange={event => setFrom(event.target.value)}
              />
            </label>
            <label className="grid gap-1 text-sm font-medium">
              {t('workshop.range.through')}
              <input
                className={inputClass}
                type="date"
                value={through}
                required
                aria-invalid={invalid}
                aria-describedby={invalid ? errorId : undefined}
                onChange={event => setThrough(event.target.value)}
              />
            </label>
          </div>
        ) : (
          <label className="grid gap-1 text-sm font-medium">
            {t('workshop.range.snapshotDay')}
            <input
              className={inputClass}
              type="date"
              value={asOf}
              max={state.today}
              required
              aria-invalid={invalid}
              aria-describedby={invalid ? errorId : undefined}
              onChange={event => setAsOf(event.target.value)}
            />
          </label>
        )}
        {invalid && (
          <p id={errorId} role="alert" className="text-sm text-rose-700 dark:text-rose-300">
            {t(custom ? 'workshop.range.invalidRange' : 'workshop.range.invalidSnapshot')}
          </p>
        )}
        <div className="flex flex-wrap justify-end gap-2">
          <button type="button" className={secondaryClass} onClick={onClose}>
            {t('gearPages.actions.cancel')}
          </button>
          <button type="submit" className={primaryClass}>
            {t('workshop.range.apply')}
          </button>
        </div>
      </form>
    </WorkshopDialog>
  )
}
