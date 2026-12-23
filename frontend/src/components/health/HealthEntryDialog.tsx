import { type SyntheticEvent, useId, useRef, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { ChevronDown } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { ApiError } from '@/api/client'
import ConfirmModal from '@/components/ConfirmModal'
import { ModalShell } from '@/components/ui/ModalShell'
import { Spinner } from '@/components/ui/Spinner'
import { useUserProfile } from '@/hooks/useUserProfile'
import { fmtLocalDateTimeInput } from '@/lib/format'
import { useToast } from '@/lib/toast'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { cn } from '@/lib/utils'
import {
  type HealthEntry,
  type HealthField,
  type HealthFieldError,
  type HealthFieldValues,
  healthFieldLimits,
  previewBmi,
  readHealthEntries,
} from './healthEntry'

const INPUT_CLASS =
  'w-full rounded-md border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100 px-3 py-1.5 text-sm focus:outline-none focus:ring-1 focus:ring-accent-DEFAULT'
const LABEL_CLASS = 'block text-sm font-medium text-neutral-700 dark:text-neutral-300'
/** The API accepts no older measurement. */
const EARLIEST_TIME = '1900-01-02T00:00'

const LINK_CLASS =
  'cursor-pointer text-sm text-accent-DEFAULT hover:underline disabled:cursor-not-allowed disabled:opacity-50'

const MORE_BODY_FIELDS = [
  'muscleMass',
  'boneMass',
  'leanBodyMass',
  'skeletalMuscle',
  'protein',
  'subcutaneousFat',
  'bodyWater',
] as const satisfies readonly HealthField[]

interface FieldProps {
  field: HealthField
  value: string
  error?: HealthFieldError
  /** Id of a text elsewhere in the form that belongs to the value. */
  describedBy?: string
  readOnly: boolean
  onChange: (field: HealthField, value: string) => void
}

function MeasurementField({ field, value, error, describedBy, readOnly, onChange }: FieldProps) {
  const { t } = useTranslation()
  const { options } = useUnitFormatters()
  const id = useId()
  const { min, max, unit } = healthFieldLimits(field, options.units)
  const limit = (n: number) => n.toLocaleString(options.locale)
  return (
    <div className="min-w-0 flex-1 space-y-1">
      <label htmlFor={id} className={LABEL_CLASS}>
        {t(`healthDialogs.${field}`)}
      </label>
      <div className="relative">
        {/* A text field, because a number field rejects the comma in some browsers. */}
        <input
          id={id}
          type="text"
          inputMode="decimal"
          autoComplete="off"
          value={value}
          readOnly={readOnly}
          onChange={e => onChange(field, e.target.value)}
          aria-invalid={error != null}
          aria-describedby={error ? `${id}-error` : describedBy}
          className={cn(INPUT_CLASS, 'pr-12 tabular-nums', error && 'border-red-500 dark:border-red-500')}
        />
        <span className="pointer-events-none absolute right-3 top-1/2 -translate-y-1/2 text-xs text-neutral-400">
          {unit}
        </span>
      </div>
      {error && (
        <p id={`${id}-error`} className="text-xs text-red-600 dark:text-red-400">
          {error === 'range'
            ? t('healthDialogs.range', { min: limit(min), max: limit(max), unit })
            : t(`healthDialogs.${error}`)}
        </p>
      )}
    </div>
  )
}

/** Enter weight, blood pressure and resting heart rate in one go. */
export default function HealthEntryDialog({ onClose }: { onClose: () => void }) {
  const { t, i18n } = useTranslation()
  const { options } = useUnitFormatters()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const titleId = useId()
  const timeId = useId()
  const bmiId = useId()
  const formRef = useRef<HTMLFormElement>(null)

  const [values, setValues] = useState<HealthFieldValues>({})
  const [chosenTime, setChosenTime] = useState<string | null>(null) // null is now, empty while it is typed
  // Stays the same while a time is typed: a new limit makes browsers clear the unfinished field.
  const [latestTime, setLatestTime] = useState('')
  const [showMore, setShowMore] = useState(false)
  const [errors, setErrors] = useState<Partial<Record<HealthField, HealthFieldError>>>({})
  const [formError, setFormError] = useState<'future' | 'empty' | 'invalidTime' | 'refused' | null>(null)
  const [conflicts, setConflicts] = useState<HealthEntry[]>([])

  const { data: profile } = useUserProfile()
  const bmi = previewBmi(values, profile?.height_cm, options.units)

  const names = (entries: HealthEntry[]) =>
    new Intl.ListFormat(i18n.language, { style: 'long', type: 'conjunction' }).format(entries.map(e => t(e.labelKey)))

  const { mutate, isPending } = useMutation({
    // Without a connection the request fails at once instead of waiting for one.
    networkMode: 'always',
    mutationFn: ({ entries, override }: { entries: HealthEntry[]; override: boolean }) =>
      Promise.allSettled(entries.map(entry => entry.save(override))),
    onSuccess: (results, { entries, override }) => {
      const saved: HealthEntry[] = []
      const conflicting: HealthEntry[] = []
      const failed: HealthEntry[] = []
      let refused = false
      results.forEach((result, i) => {
        if (result.status === 'fulfilled') {
          saved.push(entries[i])
        } else if (result.reason instanceof ApiError && result.reason.status === 409 && !override) {
          conflicting.push(entries[i])
        } else {
          failed.push(entries[i])
          refused ||= result.reason instanceof ApiError && result.reason.status === 400
        }
      })
      if (saved.length > 0) {
        void queryClient.invalidateQueries({ queryKey: ['health'] })
        void queryClient.invalidateQueries({ queryKey: ['analytics'] })
      }
      if (failed.length > 0) {
        addToast({
          type: 'error',
          title: t('healthDialogs.saveFailed', { values: names(failed) }),
          duration: 0,
        })
      }
      // The form checks the values itself. What remains is the time, which depends on the clock of the device.
      if (refused) setFormError('refused')
      setConflicts(conflicting)
      // Only what is not stored yet stays in the form.
      const stored = new Set(saved.flatMap(entry => [...entry.fields]))
      const rest = Object.entries(values).filter(([field, value]) => value && !stored.has(field as HealthField))
      setValues(Object.fromEntries(rest))
      if (rest.length === 0) {
        addToast({ type: 'success', title: t('healthDialogs.saved') })
        onClose()
      } else if (saved.length > 0) {
        addToast({ type: 'success', title: t('healthDialogs.savedValues', { values: names(saved) }) })
      }
    },
  })

  function change(field: HealthField, value: string) {
    setValues(current => ({ ...current, [field]: value }))
    setErrors({})
    setFormError(null)
  }

  const focusInvalid = () =>
    requestAnimationFrame(() => formRef.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus())

  function submit(e: SyntheticEvent) {
    e.preventDefault()
    if (isPending) return
    const at = chosenTime == null ? new Date() : new Date(chosenTime)
    // While a year is typed, its first digits already are a valid year.
    if (Number.isNaN(at.getTime()) || at < new Date(EARLIEST_TIME)) {
      setFormError('invalidTime')
      focusInvalid()
      return
    }
    const { errors: found, entries } = readHealthEntries(values, at.toISOString(), options.units)
    setErrors(found)
    if (Object.keys(found).length > 0) {
      if (MORE_BODY_FIELDS.some(field => found[field])) setShowMore(true)
      focusInvalid()
      return
    }
    if (entries.length === 0) {
      setFormError('empty')
      return
    }
    if (at.getTime() > Date.now()) {
      setFormError('future')
      focusInvalid()
      return
    }
    setFormError(null)
    mutate({ entries, override: false })
  }

  if (conflicts.length > 0) {
    return (
      <ConfirmModal
        title={t('healthDialogs.conflictTitle')}
        message={t('healthDialogs.conflictMessage', { values: names(conflicts) })}
        confirmLabel={t('healthDialogs.replaceValues')}
        confirmClass="bg-accent-DEFAULT hover:bg-accent-600"
        isPending={isPending}
        onClose={() => {
          if (!isPending) setConflicts([])
        }}
        onConfirm={() => mutate({ entries: conflicts, override: true })}
      />
    )
  }

  // The result of a running save is shown in this dialog.
  const close = () => {
    if (!isPending) onClose()
  }

  const timeError = formError != null && formError !== 'empty'

  const field = (name: HealthField) => (
    <MeasurementField
      key={name}
      field={name}
      value={values[name] ?? ''}
      error={errors[name]}
      describedBy={name === 'weight' && bmi != null ? bmiId : undefined}
      readOnly={isPending}
      onChange={change}
    />
  )

  return (
    <ModalShell
      onClose={close}
      maxWidth="max-w-md"
      className="mx-4 w-full max-h-[90vh] overflow-y-auto"
      ariaLabelledBy={titleId}
    >
      <form ref={formRef} onSubmit={submit} noValidate className="space-y-5">
        <h2 id={titleId} className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
          {t('healthDialogs.title')}
        </h2>

        <div className="space-y-3">
          <div className="flex gap-3">
            {field('weight')}
            {field('bodyFat')}
          </div>
          {/* On a line that is always there, so that nothing moves while a weight is typed. */}
          <div className="flex items-center justify-between gap-3">
            <button
              type="button"
              onClick={() => setShowMore(open => !open)}
              aria-expanded={showMore}
              className="flex min-w-0 cursor-pointer items-center gap-1 text-sm text-neutral-600 hover:text-neutral-900 dark:text-neutral-400 dark:hover:text-neutral-200"
            >
              <ChevronDown
                className={cn('size-4 shrink-0 transition-transform', showMore && 'rotate-180')}
                aria-hidden="true"
              />
              <span className="truncate">{t('healthDialogs.moreBodyValues')}</span>
            </button>
            {bmi != null && (
              <span id={bmiId} className="shrink-0 text-sm tabular-nums text-neutral-600 dark:text-neutral-400">
                {t('healthDialogs.bmi', {
                  value: bmi.toLocaleString(options.locale, { minimumFractionDigits: 1, maximumFractionDigits: 1 }),
                })}
              </span>
            )}
          </div>
          {showMore && <div className="grid grid-cols-2 items-end gap-3">{MORE_BODY_FIELDS.map(field)}</div>}
        </div>

        <fieldset>
          <legend className="sr-only">{t('healthDialogs.bloodPressure')}</legend>
          <div className="grid grid-cols-3 gap-3">
            {field('systolic')}
            {field('diastolic')}
            {field('pulse')}
          </div>
        </fieldset>

        <div className="grid grid-cols-2 gap-3">{field('restingHeartRate')}</div>

        <div className="flex min-h-9 flex-wrap items-center gap-x-3 gap-y-1">
          {chosenTime == null ? (
            <>
              <span className={LABEL_CLASS}>{t('healthDialogs.time')}</span>
              <span className="text-sm text-neutral-900 dark:text-neutral-100">{t('healthDialogs.now')}</span>
              <button
                type="button"
                className={LINK_CLASS}
                disabled={isPending}
                onClick={() => {
                  const now = fmtLocalDateTimeInput(new Date())
                  setLatestTime(now)
                  setChosenTime(now)
                }}
              >
                {t('healthDialogs.changeTime')}
              </button>
            </>
          ) : (
            <>
              <label htmlFor={timeId} className={LABEL_CLASS}>
                {t('healthDialogs.time')}
              </label>
              <input
                id={timeId}
                type="datetime-local"
                value={chosenTime}
                readOnly={isPending}
                min={EARLIEST_TIME}
                max={latestTime}
                aria-invalid={timeError}
                aria-describedby={timeError ? `${timeId}-error` : undefined}
                onChange={e => {
                  setFormError(null)
                  // Empty while a part of it is missing, for example after the first digit of a day.
                  setChosenTime(e.target.value)
                }}
                className={cn(INPUT_CLASS, 'w-auto', timeError && 'border-red-500 dark:border-red-500')}
              />
              <button
                type="button"
                className={LINK_CLASS}
                disabled={isPending}
                onClick={() => {
                  setFormError(null)
                  setChosenTime(null)
                }}
              >
                {t('healthDialogs.useNow')}
              </button>
            </>
          )}
        </div>

        {formError && (
          <p id={`${timeId}-error`} role="alert" className="text-sm text-red-600 dark:text-red-400">
            {t(`healthDialogs.${formError}`)}
          </p>
        )}

        <div className="flex justify-end gap-2">
          <button
            type="button"
            onClick={close}
            disabled={isPending}
            className="cursor-pointer rounded-lg border border-neutral-300 px-3 py-1.5 text-sm font-medium text-neutral-700 transition-colors hover:bg-neutral-100 disabled:cursor-not-allowed disabled:opacity-50 dark:border-neutral-600 dark:text-neutral-300 dark:hover:bg-neutral-800"
          >
            {t('common.cancel')}
          </button>
          <button
            type="submit"
            disabled={isPending}
            className="inline-flex cursor-pointer items-center gap-1.5 rounded-lg bg-accent-DEFAULT px-3 py-1.5 text-sm font-medium text-white transition-colors hover:bg-accent-600 disabled:cursor-not-allowed disabled:opacity-50"
          >
            {isPending && <Spinner className="size-3.5" />}
            {isPending ? t('healthDialogs.saving') : t('healthDialogs.save')}
          </button>
        </div>
      </form>
    </ModalShell>
  )
}
