import { useId } from 'react'
import { useTranslation } from 'react-i18next'
import {
  compareChangeInstants,
  entryNumber,
  resolveChangeTime,
  withSeconds,
  type ChangeTimeContext,
  type ChangeTimeMode,
  type ChangeTimeValue,
} from './changeTimeValue'
import { formatChangeInstant, changeLocalFields } from './dates'
import { Spinner } from '@/components/ui/Spinner'
import { fieldClass, inputClass } from './controls'
import { operationKindLabel } from './partPresentation'

export type { ChangeTimeValue } from './changeTimeValue'

interface ChangeTimeProps extends ChangeTimeContext {
  value: ChangeTimeValue
  onChange: (value: ChangeTimeValue) => void
  allowDateOnly?: boolean
  disabled?: boolean
  /** What was recorded at this time is being read. */
  loading?: boolean
}

export function ChangeTime({ value, onChange, allowDateOnly, disabled, loading, ...context }: ChangeTimeProps) {
  const { t, i18n } = useTranslation()
  const id = useId()
  const { zone, activities, operations, original } = context
  const resolved = resolveChangeTime(value, context)
  const hasDate = value.mode === 'date' || value.mode === 'dateOnly'
  const hasActivity = value.mode === 'before' || value.mode === 'after'
  // What nobody has filled in yet is not wrong; the form says what it still needs.
  const untouched = (hasDate && value.date === undefined) || (hasActivity && value.activityId === undefined)
  const invalid = !resolved.ok && !untouched
  const withoutOrder = value.beforeId ? resolveChangeTime({ ...value, beforeId: undefined }, context) : resolved
  const withoutOffset =
    hasDate && value.offsetSeconds !== undefined
      ? resolveChangeTime({ ...value, offsetSeconds: undefined, beforeId: undefined }, context)
      : withoutOrder
  const candidates = withoutOffset.ok ? undefined : withoutOffset.candidates
  const equalTime =
    value.mode !== 'now' && withoutOrder.ok
      ? operations?.filter(op => compareChangeInstants(op.at, withoutOrder.at) === 0).sort((a, b) => a.order - b.order)
      : undefined
  const modes: ChangeTimeMode[] = ['now', 'date']
  if (allowDateOnly || value.mode === 'dateOnly') modes.push('dateOnly')
  if (activities?.length || hasActivity) modes.push('before', 'after')
  if (original || value.mode === 'original') modes.push('original')

  function updateTime(update: Partial<ChangeTimeValue>) {
    onChange({ ...value, beforeId: undefined, ...update })
  }

  return (
    <fieldset className="grid min-w-0 gap-2" disabled={disabled} aria-describedby={id}>
      <legend className="mb-1 text-sm font-medium">{t('workshop.changes.time.title')}</legend>
      <select
        aria-label={t('workshop.changes.time.title')}
        value={value.mode}
        className={inputClass}
        onChange={event => {
          const mode = event.target.value as ChangeTimeMode
          const local = changeLocalFields(zone, new Date())
          // A time prefilled from now is given to the minute; seconds are only kept where someone entered them.
          updateTime({ mode, date: value.date || local.date, time: value.time || local.time.slice(0, 5) })
        }}
      >
        {modes.map(mode => (
          <option key={mode} value={mode}>
            {t(`workshop.changes.time.modes.${mode}`)}
          </option>
        ))}
      </select>
      {hasDate && (
        <div className="grid gap-2 sm:grid-cols-2">
          <div className="grid gap-1">
            <label htmlFor={`${id}-date`} className="text-sm font-medium">
              {t('workshop.changes.time.date')}
            </label>
            <div className="flex items-center gap-2">
              <input
                id={`${id}-date`}
                type="date"
                className={inputClass}
                value={value.date ?? ''}
                aria-invalid={invalid}
                onChange={event => updateTime({ date: event.target.value, offsetSeconds: undefined })}
              />
              <button
                type="button"
                data-edits
                className="shrink-0 rounded text-sm text-accent-DEFAULT hover:underline focus-visible:outline-2 focus-visible:outline-accent-DEFAULT"
                onClick={() => updateTime({ date: changeLocalFields(zone, new Date()).date, offsetSeconds: undefined })}
              >
                {t('workshop.changes.time.today')}
              </button>
            </div>
          </div>
          {value.mode === 'date' && (
            <label className={fieldClass}>
              {t('workshop.changes.time.clock')}
              <input
                type="time"
                className={inputClass}
                step={withSeconds(value.time) ? 1 : 60}
                value={value.time ?? ''}
                aria-invalid={invalid}
                onChange={event => updateTime({ time: event.target.value, offsetSeconds: undefined })}
              />
            </label>
          )}
        </div>
      )}
      {hasActivity && (
        <label className={fieldClass}>
          {t('workshop.changes.time.activity')}
          <select
            value={value.activityId ?? ''}
            className={inputClass}
            onChange={event => updateTime({ activityId: event.target.value })}
          >
            <option value="">{t('workshop.changes.time.chooseActivity')}</option>
            {activities?.map(item => (
              <option key={item.id} value={item.id}>
                {t('workshop.changes.time.activityOption', {
                  title: item.title,
                  at: formatChangeInstant(item.startedAt, i18n.language, zone),
                })}
              </option>
            ))}
          </select>
        </label>
      )}
      {candidates && (
        <label className={fieldClass}>
          {t('workshop.changes.time.offset')}
          <select
            value={value.offsetSeconds ?? ''}
            className={inputClass}
            onChange={event =>
              updateTime({ offsetSeconds: event.target.value ? Number(event.target.value) : undefined })
            }
          >
            <option value="">{t('workshop.changes.time.chooseOffset')}</option>
            {candidates.map(candidate => (
              <option key={candidate.at} value={candidate.offsetSeconds}>
                {formatChangeInstant(candidate.at, i18n.language, zone, { zoneName: true })}
              </option>
            ))}
          </select>
        </label>
      )}
      {(!!equalTime?.length || !!value.beforeId) && (
        <label className={fieldClass}>
          {t('workshop.changes.time.sameInstant')}
          <select
            value={value.beforeId ?? ''}
            className={inputClass}
            onChange={event => updateTime({ beforeId: event.target.value || undefined })}
          >
            <option value="">
              {t(value.mode === 'original' ? 'workshop.changes.time.originalOrder' : 'workshop.changes.time.afterAll')}
            </option>
            {value.beforeId && !equalTime?.some(op => op.id === value.beforeId) && (
              <option value={value.beforeId} disabled>
                {t('workshop.changes.time.errors.orderChanged')}
              </option>
            )}
            {equalTime?.map(op => (
              <option key={op.id} value={op.id}>
                {t('workshop.changes.time.beforeOperation', {
                  operation: t(operationKindLabel(op.kind)),
                  number: entryNumber(op),
                })}
              </option>
            ))}
          </select>
        </label>
      )}
      <div id={id} className="text-sm text-neutral-600 dark:text-neutral-400">
        <p>{t('workshop.changes.time.zone', { zone })}</p>
        {value.mode === 'dateOnly' && <p>{t('workshop.changes.time.dayStart')}</p>}
        {resolved.ok && value.mode !== 'now' && (
          <p className="flex items-center gap-2">
            <time dateTime={resolved.at}>{formatChangeInstant(resolved.at, i18n.language, zone)}</time>
            {loading && (
              <span role="status">
                <Spinner />
                <span className="sr-only">{t('workshop.changes.time.loading')}</span>
              </span>
            )}
          </p>
        )}
        {original?.drifted && resolved.ok && !resolved.anchor && (
          <p>{t('workshop.history.correction.detachDriftedAnchor')}</p>
        )}
        {!resolved.ok && invalid && (
          <p role="status" className="text-rose-700 dark:text-rose-300">
            {t(`workshop.changes.time.errors.${resolved.error}`)}
          </p>
        )}
      </div>
    </fieldset>
  )
}
