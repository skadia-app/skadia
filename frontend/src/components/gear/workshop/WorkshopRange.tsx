import { useId, useState } from 'react'
import { createPortal } from 'react-dom'
import { useTranslation } from 'react-i18next'
import { CalendarDays, RotateCcw } from 'lucide-react'
import { type WorkshopPreset, type WorkshopSelection, validWorkshopDates, workshopPresets } from './selection'
import { formatLocalDay, partDate } from './dates'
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
      {editing && createPortal(<WorkshopDateDialog state={state} onClose={() => setEditing(false)} />, document.body)}
    </div>
  )
}

function WorkshopDateDialog({ state, onClose }: { state: WorkshopSelection; onClose: () => void }) {
  const { t } = useTranslation()
  const errorId = useId()
  const [from, setFrom] = useState(state.selection.from ?? '')
  const [through, setThrough] = useState(state.selection.through ?? '')
  const [submitted, setSubmitted] = useState(false)
  const valid = validWorkshopDates(from, through)
  const invalid = submitted && !valid

  return (
    <WorkshopDialog title={t('workshop.range.editDates')} onClose={onClose}>
      <form
        className="space-y-4"
        noValidate
        onSubmit={event => {
          event.preventDefault()
          setSubmitted(true)
          if (!valid) return
          state.setRange('custom', from, through)
          onClose()
        }}
      >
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
        {invalid && (
          <p id={errorId} role="alert" className="text-sm text-rose-700 dark:text-rose-300">
            {t('workshop.range.invalidRange')}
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
