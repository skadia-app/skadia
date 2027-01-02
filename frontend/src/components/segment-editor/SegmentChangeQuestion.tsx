import { DictationTextarea } from '@/components/dictation/DictationTextarea'
import { useEffect, useRef, useId, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { ArrowLeft } from 'lucide-react'
import { ApiError } from '@/api/client'
import type { SegmentFieldChange, SegmentVersionChange } from '@/api/segments'
import { ModalShell } from '@/components/ui/ModalShell'
import type { useSegmentChangeMutation } from './useSegmentChangeMutation'
import type { SegType } from './constants'
import { formatSurfaceLabel } from './segmentEdits'
import { segmentSportsText } from './segmentSportsText'
import type { SportPredicate } from '@/lib/sportSelection'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { localeForLanguage } from '@/i18n/languages'
import { EARLIEST_VERSION_DAY, formatVersionInstant, versionDayLimits } from '@/lib/segmentVersionPeriod'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { cn } from '@/lib/utils'

export const MAX_VERSION_NOTE_CHARS = 500
export const VERSION_DATE_RE = /^\d{4}-\d{2}-\d{2}$/

/** What the server wants to know before it stores the changes. */
export interface SegmentChangeRefusal {
  changed: SegmentFieldChange[]
  /** number of versions; only the one of today can be corrected */
  versions: number
  state?: string
  comparableDefault: boolean
  currentVersionValidFromAt: string | null
  versionsReadOnly?: boolean
}

export type NewVersionStartErrorReason = 'future' | 'not_after_previous' | 'read_only'
export type SegmentVersionStartErrorReason = NewVersionStartErrorReason | 'not_before_end'

export interface SegmentChangeDraft {
  choice: 'changed_since' | 'correction' | null
  validFromDay: string
  comparable: boolean
  comparableTouched: boolean
  fromManualOnly: boolean
  note: string
}

/** Going back keeps the answers, but a new question can have a different default. */
export function nextSegmentChangeDraft(
  prev: SegmentChangeDraft | null,
  comparableDefault: boolean,
  manualOnly: boolean,
): SegmentChangeDraft {
  return {
    choice: manualOnly ? 'changed_since' : prev?.fromManualOnly ? null : (prev?.choice ?? null),
    validFromDay: prev?.validFromDay ?? versionDayLimits(null).today,
    comparable: prev?.comparableTouched ? prev.comparable : !manualOnly && comparableDefault,
    comparableTouched: prev?.comparableTouched ?? false,
    fromManualOnly: manualOnly,
    note: prev?.note ?? '',
  }
}

/** The refusal in a failed request that needs an answer about its changes, otherwise null. */
export function segmentChangeRefusal(error: unknown): SegmentChangeRefusal | null {
  if (!(error instanceof ApiError) || error.json?.code !== 'segment_change_kind_required') return null
  const { changed, versions, state, comparable_default, current_version_valid_from_at, versions_read_only } = error.json
  return {
    changed: Array.isArray(changed) ? changed : [],
    versions: typeof versions === 'number' ? versions : 1,
    state: typeof state === 'string' && state ? state : undefined,
    comparableDefault: comparable_default === true,
    currentVersionValidFromAt: typeof current_version_valid_from_at === 'string' ? current_version_valid_from_at : null,
    versionsReadOnly: versions_read_only === true,
  }
}

/** Extracts the date-boundary refusal reason returned by the server for a version start date, or null. */
export function segmentVersionStartError(error: unknown): SegmentVersionStartErrorReason | null {
  if (!(error instanceof ApiError)) return null
  if (error.json?.code === 'segment_versions_read_only') return 'read_only'
  if (error.json?.code !== 'segment_version_start_invalid') return null
  const reason = error.json.reason
  if (reason === 'future' || reason === 'not_after_previous' || reason === 'not_before_end') return reason
  return null
}

interface Props {
  refusal: SegmentChangeRefusal
  /** When true, shows only the first part ("Ja, seit [Datum]") without the correction choice. */
  manualOnly?: boolean
  /** Type of the segment before the change. */
  segmentType: SegType
  draft: SegmentChangeDraft
  onDraftChange: (next: SegmentChangeDraft) => void
  saveError: string | null
  serverDateError?: NewVersionStartErrorReason | null
  /** Optional notice rendered above the question options (e.g. conflict reload banner). */
  banner?: ReactNode
  /** Disables saving (e.g. when a conflict reload failed) while keeping Back usable. */
  submitDisabled?: boolean
  isPending?: boolean
  onAnswer: (change: SegmentVersionChange) => void
  onBack: () => void
}

export const FIELD_LABELS: Record<string, string> = {
  course: 'segmentEdit.change.course',
  segment_type: 'segmentEdit.fields.segmentType',
  allowed_predicates: 'segmentEdit.fields.allowedSports',
  bidirectional: 'segmentEdit.fields.bidirectional',
  surface: 'segmentEditor.sidebar.surface',
  climb_type: 'segmentEdit.fields.climbType',
  elevation_kind: 'segmentDetail.versions.remove.fields.elevationKind',
  terrain_type: 'segmentDetail.versions.remove.fields.terrainType',
  reversed: 'segmentDetail.performanceFilters.direction',
  sac_scale: 'segmentEditor.sidebar.sacScale',
  mtb_scale: 'segmentEditor.sidebar.mtbScale',
  difficulty_color: 'segmentEditor.sidebar.difficulty',
}

type QuestionTopic = 'way' | 'rules' | 'both'

function formatClimbTypeValue(text: string, t: ReturnType<typeof useTranslation>['t']): string {
  if (text === 'bergfahrt') return t('segmentDetail.activityList.directions.liftUp')
  if (text === 'talfahrt') return t('segmentDetail.activityList.directions.liftDown')
  return t(`segmentDetail.climbTypes.${text}`, { defaultValue: text })
}

function formatChangeValue(field: string, value: unknown, t: ReturnType<typeof useTranslation>['t']): string {
  if (value == null || value === '') return t('segmentEdit.change.noValue')
  if (typeof value === 'boolean') return value ? t('common.yes') : t('common.no')
  const text = String(value)
  switch (field) {
    case 'segment_type':
    case 'terrain_type':
      return t(`segmentDetail.types.${text}`, { defaultValue: text })
    case 'elevation_kind':
      return t(`segmentsList.elevationKinds.${text}`, { defaultValue: text })
    case 'climb_type':
      return formatClimbTypeValue(text, t)
    case 'difficulty_color':
      return t(`segmentEditor.difficultyColors.${text}`, { defaultValue: text })
    case 'surface':
      return formatSurfaceLabel(text, t) ?? text
    default:
      return text
  }
}

/** null when the change follows from the new type: all sports before and after. */
function formatChangeValues(
  change: SegmentFieldChange,
  segmentType: SegType,
  newType: SegType,
  language: ReturnType<typeof supportedLanguageFrom>,
  t: ReturnType<typeof useTranslation>['t'],
): [string, string] | null {
  if (change.field === 'reversed') {
    if (change.old === change.new) return null
    return [t('segmentDetail.activityList.directions.standard'), t('segmentDetail.activityList.directions.reverse')]
  }
  if (change.field !== 'allowed_predicates') {
    return [formatChangeValue(change.field, change.old, t), formatChangeValue(change.field, change.new, t)]
  }
  const texts = { all: t('segmentEdit.change.allSports'), none: t('segmentEdit.change.noSports') }
  const describe = (value: unknown, type: SegType, grouped: boolean) =>
    value == null
      ? t('segmentEdit.change.anySport')
      : segmentSportsText(value as SportPredicate[], type, language, texts, grouped)
  const both = (grouped: boolean): [string, string] => [
    describe(change.old, segmentType, grouped),
    describe(change.new, newType, grouped),
  ]
  // Groups can hide a difference in a subtype.
  const [before, after] = both(true)
  if (before !== after) return [before, after]
  return before === texts.all ? null : both(false)
}

function versionStartErrorText(
  reason: NewVersionStartErrorReason,
  currentStartLabel: string | null,
  t: ReturnType<typeof useTranslation>['t'],
): string {
  switch (reason) {
    case 'future':
      return t('segmentEdit.change.errors.future')
    case 'not_after_previous':
      return currentStartLabel
        ? t('segmentEdit.change.errors.notAfterPrevious', { date: currentStartLabel })
        : t('segmentEdit.change.errors.notAfterPreviousGeneric')
    case 'read_only':
      return t('segmentEdit.change.errors.readOnly')
  }
}

function versionDateFeedback(
  day: string,
  limits: ReturnType<typeof versionDayLimits>,
  readOnly: boolean,
  serverError: NewVersionStartErrorReason | null | undefined,
  startLabel: string | null,
  t: ReturnType<typeof useTranslation>['t'],
) {
  const { minDay, today, startedToday } = limits
  if (readOnly || startedToday) {
    const blockedMessage = readOnly ? t('segmentEdit.change.errors.readOnly') : t('segmentEdit.change.startedToday')
    return { blockedMessage, dateError: null }
  }
  if (VERSION_DATE_RE.test(day) && day < EARLIEST_VERSION_DAY) {
    return { blockedMessage: null, dateError: t('segmentEdit.change.errors.beforeMinimum') }
  }
  let reason = serverError
  if (day > today) reason = 'future'
  if (day < minDay) reason = 'not_after_previous'
  const dateError = !VERSION_DATE_RE.test(day)
    ? t('segmentEdit.change.errors.dateRequired')
    : reason
      ? versionStartErrorText(reason, startLabel, t)
      : null
  return { blockedMessage: null, dateError }
}

function resolveQuestionTopic(changed: SegmentFieldChange[]): QuestionTopic {
  const changesWay = changed.some(change => change.concerns === 'way')
  const changesRules = changed.some(change => change.concerns === 'rules')
  if (changesWay && changesRules) return 'both'
  return changesWay ? 'way' : 'rules'
}

function resolveCorrectionCopy(
  topic: QuestionTopic,
  changed: SegmentFieldChange[],
  versions: number,
  currentStartLabel: string | null,
  t: ReturnType<typeof useTranslation>['t'],
): { label: string; effect: string } {
  if (changed.some(c => c.field === 'course')) {
    const period = currentStartLabel
      ? t('segmentEdit.change.courseSince', { date: currentStartLabel })
      : t('segmentEdit.change.courseFromStart')
    return { label: t('segmentEdit.change.courseWrong'), effect: t('segmentEdit.change.courseEffect', { period }) }
  }
  const wayFields = changed.filter(c => c.concerns === 'way')
  const singleWayLabel =
    topic === 'way' && wayFields.length === 1
      ? FIELD_LABELS[wayFields[0].field]
        ? t(FIELD_LABELS[wayFields[0].field])
        : wayFields[0].field
      : null
  const label =
    versions > 1
      ? currentStartLabel
        ? t(`segmentEdit.change.${topic}.wrongMultiSince`, { date: currentStartLabel })
        : t(`segmentEdit.change.${topic}.wrongMultiFromStart`)
      : t(`segmentEdit.change.${topic}.wrong`)
  const effect = singleWayLabel
    ? t('segmentEdit.change.way.wrongFieldEffect', { field: singleWayLabel })
    : t(`segmentEdit.change.${topic}.wrongEffect`)
  return { label, effect }
}

export interface VisibleSegmentChange {
  change: SegmentFieldChange
  labelKey?: string
  before: string
  after: string
}

export function formatVisibleSegmentChanges(
  changed: readonly SegmentFieldChange[],
  segmentType: SegType,
  language: ReturnType<typeof supportedLanguageFrom>,
  t: ReturnType<typeof useTranslation>['t'],
  context: 'edit' | 'removal' = 'edit',
): VisibleSegmentChange[] {
  const newType = (changed.find(change => change.field === 'segment_type')?.new ?? segmentType) as SegType
  return changed.flatMap(change => {
    const values = formatChangeValues(change, segmentType, newType, language, t)
    if (!values) return []
    const labelKey =
      context === 'removal' && change.field === 'climb_type'
        ? 'segmentDetail.versions.remove.fields.climbType'
        : FIELD_LABELS[change.field]
    return [{ change, labelKey, before: values[0], after: values[1] }]
  })
}

function ChangeValues({ before, after }: { before: string; after: string }) {
  const { t } = useTranslation()
  return (
    <>
      <span className="text-neutral-500 dark:text-neutral-400">{before}</span>
      <span aria-hidden> → </span>
      <span className="sr-only">{t('segmentEdit.change.becomes')}</span>
      <span className="font-medium">{after}</span>
    </>
  )
}

function CourseChangeValues({ change }: { change: SegmentFieldChange }) {
  const { t } = useTranslation()
  const { formatDistanceCompact } = useUnitFormatters()
  const before = formatDistanceCompact(Number(change.old), 2)
  const after = formatDistanceCompact(Number(change.new), 2)
  return before === after ? t('segmentEdit.change.courseChanged') : <ChangeValues before={before} after={after} />
}

export function ChangedFieldsList({ id, items }: { id: string; items: VisibleSegmentChange[] }) {
  const { t } = useTranslation()
  if (items.length === 0) return null
  return (
    <dl id={id} className="space-y-2 text-sm">
      {items.map(({ change, labelKey, before, after }) => {
        const label = labelKey ?? FIELD_LABELS[change.field]
        return (
          <div key={change.field}>
            <dt className="text-xs text-neutral-500 dark:text-neutral-400">{label ? t(label) : change.field}</dt>
            <dd className="break-words">
              {change.field === 'course' ? (
                <CourseChangeValues change={change} />
              ) : (
                <ChangeValues before={before} after={after} />
              )}
            </dd>
          </div>
        )
      })}
    </dl>
  )
}

function NewVersionOptionCard({
  radioName,
  manualOnly,
  sincePrefix,
  draft,
  limits,
  blockedMessage,
  dateError,
  noteTooLong,
  isPending,
  onUpdateDraft,
}: {
  radioName: string
  manualOnly: boolean
  sincePrefix: string
  draft: SegmentChangeDraft
  limits: ReturnType<typeof versionDayLimits>
  blockedMessage: string | null
  dateError: string | null
  noteTooLong: boolean
  isPending: boolean
  onUpdateDraft: (patch: Partial<SegmentChangeDraft>) => void
}) {
  const idPrefix = useId()
  const noteId = `${idPrefix}-note`
  const noteErrorId = `${idPrefix}-note-error`
  const { today, minDay } = limits
  const newVersionBlocked = Boolean(blockedMessage)
  const { t } = useTranslation()
  const dateInputId = `${idPrefix}-date`
  const dateErrorId = `${idPrefix}-date-error`
  const comparableId = `${idPrefix}-comparable`
  const disabled = newVersionBlocked || isPending
  const isSelected = draft.choice === 'changed_since' && !newVersionBlocked

  return (
    <div
      className={cn(
        'rounded-lg border p-3 transition-colors space-y-3 min-w-0',
        isSelected
          ? 'border-accent-DEFAULT bg-accent-DEFAULT/10 dark:bg-accent-DEFAULT/15'
          : 'border-neutral-300 dark:border-neutral-600',
      )}
    >
      <div className="flex flex-wrap items-center gap-2 min-w-0">
        {!manualOnly && (
          <input
            id={`${idPrefix}-opt-since`}
            type="radio"
            name={radioName}
            value="changed_since"
            checked={isSelected}
            disabled={disabled}
            onChange={() => onUpdateDraft({ choice: 'changed_since' })}
            className="accent-accent-DEFAULT cursor-pointer disabled:cursor-not-allowed"
          />
        )}
        <label
          htmlFor={manualOnly ? dateInputId : `${idPrefix}-opt-since`}
          className={cn('text-sm font-medium', !newVersionBlocked && 'cursor-pointer')}
        >
          {sincePrefix}
        </label>
        <input
          id={dateInputId}
          type="date"
          aria-label={t('segmentEdit.change.dateLabel')}
          value={draft.validFromDay}
          min={minDay}
          max={today}
          disabled={disabled}
          aria-invalid={Boolean(dateError)}
          aria-describedby={blockedMessage || dateError ? dateErrorId : undefined}
          onChange={e => onUpdateDraft({ choice: 'changed_since', validFromDay: e.target.value })}
          className={cn(
            'min-w-0 max-w-full rounded-md border bg-white px-2 py-1 text-sm text-neutral-900 focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT disabled:opacity-50 dark:bg-neutral-800 dark:text-neutral-100',
            dateError ? 'border-red-500 dark:border-red-500' : 'border-neutral-300 dark:border-neutral-600',
          )}
        />
      </div>

      {blockedMessage && (
        <p id={dateErrorId} role="status" className="text-xs text-amber-800 dark:text-amber-300">
          {blockedMessage}
        </p>
      )}

      {dateError && !newVersionBlocked && (
        <p id={dateErrorId} role="alert" className="text-xs text-red-600 dark:text-red-400">
          {dateError}
        </p>
      )}

      <p className="text-xs text-neutral-600 dark:text-neutral-400">{t('segmentEdit.change.newVersionEffect')}</p>

      <label
        htmlFor={comparableId}
        className={cn(
          'flex items-start gap-2 text-xs text-neutral-800 dark:text-neutral-200',
          newVersionBlocked ? 'cursor-not-allowed' : 'cursor-pointer',
        )}
      >
        <input
          id={comparableId}
          type="checkbox"
          checked={draft.comparable}
          disabled={disabled}
          onChange={e =>
            onUpdateDraft({
              choice: 'changed_since',
              comparable: e.target.checked,
              comparableTouched: true,
            })
          }
          className="mt-0.5 rounded border-neutral-400 dark:border-neutral-600 accent-accent-DEFAULT"
        />
        <span>{t('segmentEdit.change.comparable')}</span>
      </label>

      <div className="space-y-1">
        <label htmlFor={noteId} className="block text-xs font-medium text-neutral-600 dark:text-neutral-400">
          {t('segmentEdit.change.noteLabel')}
        </label>
        <DictationTextarea
          id={noteId}
          rows={2}
          value={draft.note}
          disabled={disabled}
          aria-invalid={noteTooLong}
          aria-describedby={noteTooLong ? noteErrorId : undefined}
          onChange={e => onUpdateDraft({ choice: 'changed_since', note: e.target.value })}
          className={cn(
            'w-full min-w-0 resize-none rounded-md border bg-white px-2.5 py-1.5 text-sm text-neutral-900 focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT disabled:opacity-50 dark:bg-neutral-800 dark:text-neutral-100',
            noteTooLong ? 'border-red-500 dark:border-red-500' : 'border-neutral-300 dark:border-neutral-600',
          )}
        />
        {noteTooLong && (
          <p id={noteErrorId} role="alert" className="text-xs text-red-600 dark:text-red-400">
            {t('segmentEdit.change.noteTooLong')}
          </p>
        )}
      </div>
    </div>
  )
}

function CorrectionOptionCard({
  radioName,
  checked,
  disabled,
  label,
  effect,
  onSelect,
}: {
  radioName: string
  checked: boolean
  disabled: boolean
  label: string
  effect: string
  onSelect: () => void
}) {
  return (
    <label
      className={cn(
        'flex cursor-pointer items-start gap-2.5 rounded-lg border p-3 transition-colors',
        checked
          ? 'border-accent-DEFAULT bg-accent-DEFAULT/10 dark:bg-accent-DEFAULT/15'
          : 'border-neutral-300 hover:border-neutral-400 dark:border-neutral-600 dark:hover:border-neutral-500',
      )}
    >
      <input
        type="radio"
        name={radioName}
        value="correction"
        checked={checked}
        disabled={disabled}
        onChange={onSelect}
        className="mt-0.5 accent-accent-DEFAULT cursor-pointer"
      />
      <span className="min-w-0 flex-1">
        <span className="block text-sm font-medium text-neutral-900 dark:text-neutral-100">{label}</span>
        <span className="mt-0.5 block text-xs text-neutral-600 dark:text-neutral-400">{effect}</span>
      </span>
    </label>
  )
}

export function SegmentChangeQuestion({
  refusal,
  manualOnly = false,
  segmentType,
  draft,
  onDraftChange,
  serverDateError,
  saveError,
  banner,
  submitDisabled = false,
  isPending = false,
  onAnswer,
  onBack,
}: Props) {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const locale = localeForLanguage(language)
  const idPrefix = useId()
  const { changed, versions, currentVersionValidFromAt, versionsReadOnly } = refusal

  const limits = versionDayLimits(currentVersionValidFromAt)
  const { zone } = limits
  const currentStartLabel = currentVersionValidFromAt
    ? formatVersionInstant(currentVersionValidFromAt, [currentVersionValidFromAt], { timeZone: zone, locale })
    : null

  const changes = resolveQuestionTopic(changed)
  const topic = manualOnly ? 'way' : changes
  const { choice } = draft
  const trimmedNote = draft.note.trim()
  const noteTooLong = Array.from(trimmedNote).length > MAX_VERSION_NOTE_CHARS

  const { blockedMessage, dateError } = versionDateFeedback(
    draft.validFromDay,
    limits,
    Boolean(versionsReadOnly),
    serverDateError,
    currentStartLabel,
    t,
  )
  const canSubmit =
    !isPending &&
    !submitDisabled &&
    (choice === 'correction' || (choice === 'changed_since' && !blockedMessage && !dateError && !noteTooLong))
  const updateDraft = (patch: Partial<SegmentChangeDraft>) => onDraftChange({ ...draft, ...patch })

  function handleSubmit() {
    if (!canSubmit || !choice) return
    if (choice === 'correction') {
      onAnswer({ kind: 'correction' })
      return
    }
    onAnswer({
      kind: 'changed_since',
      valid_from_day: draft.validFromDay,
      time_zone: zone,
      comparable: draft.comparable,
      ...(trimmedNote ? { note: trimmedNote } : {}),
    })
  }

  const backRef = useRef<HTMLButtonElement>(null)
  useEffect(() => {
    // A soft keyboard can cover part of the layout viewport even with dvh.
    const viewport = window.visualViewport
    const panel = backRef.current?.parentElement
    if (!viewport || !panel) return
    const resize = () => {
      if (viewport.scale !== 1) {
        panel.style.maxHeight = ''
        panel.style.marginBottom = ''
        return
      }
      panel.style.maxHeight = Math.min(window.innerHeight * 0.9, viewport.height) + 'px'
      panel.style.marginBottom = Math.max(0, window.innerHeight - viewport.offsetTop - viewport.height) + 'px'
    }
    resize()
    viewport.addEventListener('resize', resize)
    viewport.addEventListener('scroll', resize)
    return () => {
      viewport.removeEventListener('resize', resize)
      viewport.removeEventListener('scroll', resize)
    }
  }, [])
  const titleId = `${idPrefix}-title`
  const listId = `${idPrefix}-list`
  const radioName = `${idPrefix}-choice`
  const correction = resolveCorrectionCopy(topic, changed, versions, currentStartLabel, t)
  const visibleChanges = formatVisibleSegmentChanges(changed, segmentType, language, t)
  const sincePrefix = topic === 'rules' ? t('segmentEdit.change.appliesSince') : t('segmentEdit.change.yesSince')

  return (
    <ModalShell
      onClose={isPending ? () => {} : onBack}
      maxWidth="max-w-md"
      className="mx-3 w-full min-w-0 max-h-[90dvh] space-y-4 overflow-y-auto compact:mx-0 compact:self-end compact:rounded-b-none compact:p-4 compact:[&_button]:min-h-11 compact:[&_label]:min-h-11 compact:[&_input[type=date]]:min-h-11 compact:[&_textarea]:text-base"
      ariaLabelledBy={titleId}
      ariaDescribedBy={visibleChanges.length > 0 ? listId : undefined}
    >
      {/* First in the dialog, so that Enter right after saving triggers nothing. */}
      <button
        type="button"
        ref={backRef}
        onClick={onBack}
        disabled={isPending}
        className="-ml-1 inline-flex cursor-pointer items-center gap-1 rounded px-1 text-sm text-accent-DEFAULT hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT disabled:opacity-50"
      >
        <ArrowLeft className="h-4 w-4 shrink-0" aria-hidden />
        {t('common.back')}
      </button>

      <h2 id={titleId} className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
        {t(`segmentEdit.change.${topic}.title`)}
      </h2>

      {banner}

      <ChangedFieldsList id={listId} items={visibleChanges} />

      <div className="space-y-3" role={manualOnly ? undefined : 'radiogroup'} aria-labelledby={titleId}>
        <NewVersionOptionCard
          radioName={radioName}
          manualOnly={manualOnly}
          sincePrefix={sincePrefix}
          draft={draft}
          limits={limits}
          blockedMessage={blockedMessage}
          dateError={dateError}
          noteTooLong={noteTooLong}
          isPending={isPending}
          onUpdateDraft={updateDraft}
        />

        {!manualOnly && (
          <CorrectionOptionCard
            radioName={radioName}
            checked={draft.choice === 'correction'}
            disabled={isPending}
            label={correction.label}
            effect={correction.effect}
            onSelect={() => updateDraft({ choice: 'correction' })}
          />
        )}
      </div>

      {changes === 'both' && (
        <p className="text-xs text-neutral-600 dark:text-neutral-400">{t('segmentEdit.change.both.hint')}</p>
      )}

      {saveError && (
        <p role="alert" className="text-sm text-red-600 dark:text-red-400">
          {saveError}
        </p>
      )}
      <div className="flex justify-end pt-1">
        <button
          type="button"
          onClick={handleSubmit}
          disabled={!canSubmit}
          className="cursor-pointer rounded-lg bg-accent-DEFAULT px-4 py-1.5 text-sm font-medium text-white transition-colors hover:bg-accent-600 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT disabled:cursor-not-allowed disabled:opacity-50"
        >
          {isPending ? t('segmentEdit.actions.saving') : t('segmentEdit.actions.save')}
        </button>
      </div>
    </ModalShell>
  )
}

export function SegmentMutationQuestion({
  mutation,
  segmentType,
}: {
  mutation: ReturnType<typeof useSegmentChangeMutation>
  segmentType: SegType
}) {
  if (!mutation.question || !mutation.questionDraft) return null
  return (
    <SegmentChangeQuestion
      refusal={mutation.question.refusal}
      manualOnly={mutation.question.manualOnly}
      segmentType={segmentType}
      draft={mutation.questionDraft}
      onDraftChange={mutation.updateDraft}
      serverDateError={mutation.serverDateError}
      saveError={mutation.questionSaveError}
      isPending={mutation.isPending}
      onAnswer={mutation.answerQuestion}
      onBack={mutation.closeQuestion}
    />
  )
}
