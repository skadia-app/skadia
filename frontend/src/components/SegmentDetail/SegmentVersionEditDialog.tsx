import { DictationTextarea } from '@/components/dictation/DictationTextarea'
import { useEffect, useId, useRef, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import type { TFunction } from 'i18next'
import { ArrowLeft } from 'lucide-react'
import { ApiError } from '@/api/client'
import {
  deleteSegmentVersion,
  fetchSegment,
  fetchSegmentVersions,
  updateSegmentVersion,
  type Segment,
  type SegmentVersionPeriod,
  type SegmentVersions,
  type UpdateSegmentVersionPayload,
  type DeleteSegmentVersionPayload,
} from '@/api/segments'
import { ModalShell } from '@/components/ui/ModalShell'
import { Spinner } from '@/components/ui/Spinner'
import { ConflictNoticeBanner } from '@/components/segment-editor/ConflictNoticeBanner'
import {
  ChangedFieldsList,
  formatVisibleSegmentChanges,
  MAX_VERSION_NOTE_CHARS,
  segmentVersionStartError,
  VERSION_DATE_RE,
  type SegmentVersionStartErrorReason,
  type VisibleSegmentChange,
} from '@/components/segment-editor/SegmentChangeQuestion'
import type { SegType } from '@/components/segment-editor/constants'
import { isSegType } from '@/components/segment-editor/segmentEdits'
import {
  isSegmentChangedError,
  saveErrorText,
  useSegmentConflictReload,
} from '@/components/segment-editor/useSegmentChangeMutation'
import { useZoneConfirmation } from '@/hooks/useZoneConfirmation'
import { useToast } from '@/lib/toast'
import { invalidateSegmentResults } from '@/lib/valueCheckInvalidation'
import { fmtDateCompact } from '@/lib/format'
import { EARLIEST_VERSION_DAY, formatVersionInstant, versionEditDayLimits } from '@/lib/segmentVersionPeriod'
import { zonedDate, zonedLocalToInstant } from '@/lib/taskSchedule'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { localeForLanguage } from '@/i18n/languages'
import { cn } from '@/lib/utils'

interface Props {
  segmentId: string
  versionId: string
  onClose: () => void
  onRemoved?: (previousVersionId: string | null) => void
}

interface SnapshotData {
  segment: Segment
  versions: SegmentVersions
  state: string
}

async function loadVersionEditSnapshot(segmentId: string): Promise<SnapshotData> {
  for (let attempt = 0; attempt < 3; attempt++) {
    const [segment, versions] = await Promise.all([fetchSegment(segmentId), fetchSegmentVersions(segmentId)])
    if (!versions.state || !segment.state) {
      throw new Error('missing segment edit state')
    }
    if (segment.state === versions.state) {
      return { segment, versions, state: versions.state }
    }
  }
  throw new Error('inconsistent segment edit state')
}

const CANCEL_BUTTON =
  'cursor-pointer px-3 py-1.5 text-sm border border-neutral-300 dark:border-neutral-700 rounded-lg text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT disabled:opacity-50 disabled:cursor-not-allowed'
const PRIMARY_BUTTON =
  'cursor-pointer px-4 py-1.5 text-sm font-medium bg-accent-DEFAULT rounded-lg text-white hover:bg-accent-600 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT disabled:opacity-50 disabled:cursor-not-allowed'
const REMOVE_SECONDARY_BUTTON =
  'cursor-pointer px-3 py-1.5 text-sm font-medium border border-red-300 dark:border-red-800 rounded-lg text-red-700 dark:text-red-400 hover:bg-red-50 dark:hover:bg-red-950/40 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-red-500 disabled:opacity-50 disabled:cursor-not-allowed'
const REMOVE_CONFIRM_BUTTON =
  'cursor-pointer px-4 py-1.5 text-sm font-medium bg-red-600 hover:bg-red-700 rounded-lg text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-red-500 disabled:opacity-50 disabled:cursor-not-allowed'

function localDayFromISO(iso: string | null | undefined, zone: string): string {
  if (!iso) return ''
  const ms = Date.parse(iso)
  if (Number.isNaN(ms)) return ''
  return zonedDate(new Date(ms), zone)
}

function editDateErrorText(
  reason: Exclude<SegmentVersionStartErrorReason, 'read_only'>,
  prevStartLabel: string | null,
  maxBeforeEndLabel: string | null,
  t: TFunction,
): string {
  switch (reason) {
    case 'future':
      return t('segmentEdit.change.errors.future')
    case 'not_after_previous':
      return prevStartLabel
        ? t('segmentDetail.versions.edit.errors.notAfterPrevious', { date: prevStartLabel })
        : t('segmentDetail.versions.edit.errors.notAfterPreviousGeneric')
    case 'not_before_end':
      return maxBeforeEndLabel
        ? t('segmentDetail.versions.edit.errors.notBeforeEnd', { date: maxBeforeEndLabel })
        : t('segmentDetail.versions.edit.errors.notBeforeEndGeneric')
  }
}

function validateEditDay(
  day: string,
  dayChanged: boolean,
  limits: ReturnType<typeof versionEditDayLimits>,
  serverError: SegmentVersionStartErrorReason | null,
  prevStartLabel: string | null,
  maxBeforeEndLabel: string | null,
  t: TFunction,
): string | null {
  if (serverError && serverError !== 'read_only') {
    return editDateErrorText(serverError, prevStartLabel, maxBeforeEndLabel, t)
  }
  if (!dayChanged) return null
  if (!VERSION_DATE_RE.test(day)) return t('segmentEdit.change.errors.dateRequired')
  if (day < EARLIEST_VERSION_DAY) return t('segmentEdit.change.errors.beforeMinimum')
  if (day > limits.today) return editDateErrorText('future', prevStartLabel, maxBeforeEndLabel, t)
  if (day < limits.minDay) return editDateErrorText('not_after_previous', prevStartLabel, maxBeforeEndLabel, t)
  if (limits.maxBeforeEnd && day > limits.maxBeforeEnd) {
    return editDateErrorText('not_before_end', prevStartLabel, maxBeforeEndLabel, t)
  }
  return null
}

function findVersionContext(versions: SegmentVersionPeriod[], versionId: string) {
  const index = versions.findIndex(v => v.id === versionId)
  if (index < 0) return { target: null, previous: null }
  return {
    target: versions[index],
    previous: index > 0 ? versions[index - 1] : null,
  }
}

export function SegmentSnapshotLoadModal({
  title,
  isError,
  onClose,
  onRetry,
}: {
  title: string
  isError: boolean
  onClose: () => void
  onRetry: () => void
}) {
  const { t } = useTranslation()
  const titleId = useId()
  return (
    <ModalShell
      onClose={onClose}
      maxWidth="max-w-md"
      className="mx-3 w-full min-w-0 max-h-[90dvh] overflow-y-auto space-y-4"
      ariaLabelledBy={titleId}
    >
      <h2 id={titleId} className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
        {title}
      </h2>
      {isError ? (
        <p role="alert" className="text-sm text-red-600 dark:text-red-400">
          {t('common.viewLoadError')}
        </p>
      ) : (
        <p role="status" className="flex items-center gap-2 text-sm">
          <Spinner />
          {t('common.loading')}
        </p>
      )}
      <div className="flex flex-wrap justify-end gap-2">
        <button type="button" className={CANCEL_BUTTON} onClick={onClose}>
          {t('common.cancel')}
        </button>
        {isError && (
          <button type="button" className={PRIMARY_BUTTON} onClick={onRetry}>
            {t('common.retry')}
          </button>
        )}
      </div>
    </ModalShell>
  )
}

export function SegmentVersionEditDialog({ segmentId, versionId, onClose, onRemoved }: Props) {
  const { t } = useTranslation()
  const opening = useId()

  // Each opening loads its own snapshot so background refreshes never swap the edit state.
  const snapshot = useQuery({
    queryKey: ['segment-versions', segmentId, 'edit', versionId, opening],
    queryFn: () => loadVersionEditSnapshot(segmentId),
    staleTime: 'static',
    gcTime: 0,
    retry: false,
  })

  if (!snapshot.data) {
    return (
      <SegmentSnapshotLoadModal
        title={t('segmentDetail.versions.edit.titleGeneric')}
        isError={snapshot.isError}
        onClose={onClose}
        onRetry={() => void snapshot.refetch()}
      />
    )
  }

  return (
    <SegmentVersionEditForm
      segmentId={segmentId}
      versionId={versionId}
      initial={snapshot.data}
      onClose={onClose}
      onRemoved={onRemoved}
    />
  )
}

function conflictBannerMessage(versionMissing: boolean, readOnly: boolean, t: TFunction): string | undefined {
  if (versionMissing) return t('segmentDetail.versions.edit.missingVersion')
  if (readOnly) return t('segmentDetail.versions.edit.readOnlyAfterConflict')
  return undefined
}

function removalEffectiveFrom(
  previous: SegmentVersionPeriod | null,
  target: SegmentVersionPeriod | null,
): string | null {
  const targetFrom = target?.valid_from_at ?? null
  const prevUntil = previous?.valid_until_at ?? null
  if (prevUntil && targetFrom) {
    const prevMs = Date.parse(prevUntil)
    const targetMs = Date.parse(targetFrom)
    if (!Number.isNaN(prevMs) && !Number.isNaN(targetMs) && prevMs < targetMs) {
      return prevUntil
    }
  }
  return targetFrom ?? prevUntil
}

function isRemovableVersion(target: SegmentVersionPeriod | null, readOnly: boolean): boolean {
  return Boolean(target?.removal && !target.removal.blocked_reason && !readOnly)
}

function removeErrorText(error: Error, t: TFunction): string | null {
  if (isSegmentChangedError(error)) return null
  if (error instanceof ApiError) {
    if (error.json?.code === 'segment_versions_read_only') {
      return t('segmentDetail.versions.edit.readOnlyAfterConflict')
    }
    if (error.json?.code === 'segment_version_not_removable') {
      if (error.json.reason === 'from_route') return t('segmentDetail.versions.remove.fromRoute')
      if (error.json.reason === 'only_version') return t('segmentDetail.versions.remove.errors.onlyVersion')
      if (error.json.reason === 'not_newest') return t('segmentDetail.versions.remove.errors.notNewest')
    }
  }
  return saveErrorText(error, t)
}

function VersionRemovalConfirmView({
  idPrefix,
  titleId,
  summaryId,
  target,
  previous,
  effectiveDateLabel,
  visibleChanges,
  hasUnsavedEdits,
  conflictActive,
  reloading,
  reloadError,
  isPending,
  canConfirm,
  errorText,
  onRetryReload,
  onBack,
  onConfirm,
}: {
  idPrefix: string
  titleId: string
  summaryId: string
  target: SegmentVersionPeriod
  previous: SegmentVersionPeriod
  effectiveDateLabel: string | null
  visibleChanges: VisibleSegmentChange[]
  hasUnsavedEdits: boolean
  conflictActive: boolean
  reloading: boolean
  reloadError: boolean
  isPending: boolean
  canConfirm: boolean
  errorText: string | null
  onRetryReload: () => void
  onBack: () => void
  onConfirm: () => void
}) {
  const { t } = useTranslation()
  const backButtonRef = useRef<HTMLButtonElement>(null)

  // Move focus to Back when entering confirmation so accidental Enter cannot confirm removal.
  useEffect(() => {
    backButtonRef.current?.focus()
  }, [])

  const changesId = `${idPrefix}-remove-changes`
  const hasStoredNote = Boolean(target.note?.trim())
  const dropsLeaderboard = !target.comparable_with_previous

  return (
    <div className="space-y-4">
      <button
        ref={backButtonRef}
        type="button"
        onClick={onBack}
        disabled={isPending}
        className="-ml-1 inline-flex cursor-pointer items-center gap-1 rounded px-1 text-sm text-accent-DEFAULT hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT disabled:opacity-50"
      >
        <ArrowLeft className="h-4 w-4 shrink-0" aria-hidden />
        {t('common.back')}
      </button>

      <h2 id={titleId} className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
        {t('segmentDetail.versions.remove.title', { position: target.position })}
      </h2>

      {conflictActive && (
        <ConflictNoticeBanner
          message={t('segmentDetail.versions.remove.conflictNotice')}
          reloading={reloading}
          reloadError={reloadError}
          onRetry={onRetryReload}
        />
      )}

      <p id={summaryId} className="text-sm text-neutral-800 dark:text-neutral-200">
        {effectiveDateLabel
          ? t('segmentDetail.versions.remove.previousAppliesSince', {
              date: effectiveDateLabel,
              position: previous.position,
            })
          : t('segmentDetail.versions.remove.previousApplies', { position: previous.position })}
      </p>

      {visibleChanges.length > 0 && (
        <div className="space-y-2 rounded-lg border border-neutral-200 dark:border-neutral-700 bg-neutral-50 dark:bg-neutral-800/50 p-3">
          <p className="text-xs font-medium text-neutral-700 dark:text-neutral-300">
            {t('segmentDetail.versions.remove.changesTitle')}
          </p>
          <ChangedFieldsList id={changesId} items={visibleChanges} />
        </div>
      )}

      <ul className="list-disc pl-5 space-y-1.5 text-sm text-neutral-700 dark:text-neutral-300">
        <li>
          {t(
            effectiveDateLabel
              ? 'segmentDetail.versions.remove.recalculate'
              : 'segmentDetail.versions.remove.recalculateNoDate',
          )}
        </li>
        {dropsLeaderboard && <li>{t('segmentDetail.versions.remove.dropsLeaderboard')}</li>}
        {hasStoredNote && <li>{t('segmentDetail.versions.remove.noteLost')}</li>}
        {hasUnsavedEdits && <li>{t('segmentDetail.versions.remove.unsavedEditsLost')}</li>}
        <li>{t('segmentDetail.versions.remove.irreversible')}</li>
      </ul>

      {errorText && (
        <p role="alert" className="text-sm text-red-600 dark:text-red-400">
          {errorText}
        </p>
      )}

      <div className="flex flex-wrap justify-end gap-2 pt-1">
        <button type="button" onClick={onConfirm} disabled={!canConfirm} className={REMOVE_CONFIRM_BUTTON}>
          {isPending ? t('segmentDetail.versions.remove.removing') : t('segmentDetail.versions.remove.confirm')}
        </button>
      </div>
    </div>
  )
}

function VersionEditFormFields({
  idPrefix,
  disabled,
  hasEditableStart,
  hasPrevious,
  day,
  minDay,
  maxDay,
  dateError,
  note,
  noteTooLong,
  onDayChange,
  onNoteChange,
}: {
  idPrefix: string
  disabled: boolean
  hasEditableStart: boolean
  hasPrevious: boolean
  day: string
  minDay: string
  maxDay: string
  dateError: string | null
  note: string
  noteTooLong: boolean
  onDayChange: (value: string) => void
  onNoteChange: (value: string) => void
}) {
  const { t } = useTranslation()
  const dateId = `${idPrefix}-date`
  const dateErrorId = `${idPrefix}-date-error`
  const dateHintId = `${idPrefix}-date-hint`
  const noteId = `${idPrefix}-note`
  const noteErrorId = `${idPrefix}-note-error`

  return (
    <fieldset disabled={disabled} className="min-w-0 space-y-4">
      {hasEditableStart && (
        <div className="space-y-1.5">
          <label htmlFor={dateId} className="block text-xs font-medium text-neutral-700 dark:text-neutral-300">
            {t('segmentDetail.versions.edit.startLabel')}
          </label>
          <input
            id={dateId}
            type="date"
            value={day}
            min={minDay}
            max={maxDay}
            aria-invalid={Boolean(dateError)}
            aria-describedby={dateError ? `${dateErrorId} ${dateHintId}` : dateHintId}
            onChange={e => onDayChange(e.target.value)}
            className={cn(
              'w-full min-w-0 rounded-md border bg-white px-2.5 py-1.5 text-sm text-neutral-900 focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT disabled:opacity-50 dark:bg-neutral-800 dark:text-neutral-100',
              dateError ? 'border-red-500 dark:border-red-500' : 'border-neutral-300 dark:border-neutral-600',
            )}
          />
          {dateError && (
            <p id={dateErrorId} role="alert" className="text-xs text-red-600 dark:text-red-400">
              {dateError}
            </p>
          )}
          <p id={dateHintId} className="text-xs text-neutral-500 dark:text-neutral-400">
            {t(hasPrevious ? 'segmentDetail.versions.edit.startHint' : 'segmentDetail.versions.edit.startHintFirst')}
          </p>
        </div>
      )}

      <div className="space-y-1.5">
        <label htmlFor={noteId} className="block text-xs font-medium text-neutral-700 dark:text-neutral-300">
          {t('segmentEdit.change.noteLabel')}
        </label>
        <DictationTextarea
          id={noteId}
          rows={3}
          value={note}
          aria-invalid={noteTooLong}
          aria-describedby={noteTooLong ? noteErrorId : undefined}
          onChange={e => onNoteChange(e.target.value)}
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
    </fieldset>
  )
}

function buildVersionEditPayload(
  baseline: SnapshotData,
  startDayChanged: boolean,
  day: string,
  zone: string,
  noteChanged: boolean,
  trimmedNote: string,
): UpdateSegmentVersionPayload {
  return {
    state: baseline.state,
    ...(startDayChanged ? { valid_from_day: day, time_zone: zone } : {}),
    ...(noteChanged ? { note: trimmedNote } : {}),
  }
}

function boundaryLabelsForEdit(
  versions: SegmentVersionPeriod[],
  previous: SegmentVersionPeriod | null,
  maxBeforeEnd: string | undefined,
  opts: { timeZone: string; locale: string },
) {
  const allStarts = versions.map(v => v.valid_from_at)
  return {
    prevStartLabel: previous?.valid_from_at ? formatVersionInstant(previous.valid_from_at, allStarts, opts) : null,
    maxBeforeEndLabel: maxBeforeEnd
      ? fmtDateCompact(zonedLocalToInstant(maxBeforeEnd, '00:00', opts.timeZone), opts.timeZone, opts.locale)
      : null,
  }
}

function VersionEditStatusNotice({
  conflictActive,
  versionMissing,
  readOnly,
  reloading,
  reloadError,
  onRetry,
}: {
  conflictActive: boolean
  versionMissing: boolean
  readOnly: boolean
  reloading: boolean
  reloadError: boolean
  onRetry: () => void
}) {
  const { t } = useTranslation()
  const notice = useRef<HTMLParagraphElement>(null)
  useEffect(() => {
    if (versionMissing || readOnly) notice.current?.focus()
  }, [versionMissing, readOnly])
  if (conflictActive) {
    return (
      <ConflictNoticeBanner
        message={conflictBannerMessage(versionMissing, readOnly, t)}
        reloading={reloading}
        reloadError={reloadError}
        onRetry={onRetry}
      />
    )
  }
  if (!versionMissing && !readOnly) return null
  return (
    <p ref={notice} tabIndex={-1} role="alert" className="text-sm text-amber-800 dark:text-amber-200">
      {conflictBannerMessage(versionMissing, readOnly, t)}
    </p>
  )
}

function VersionEditView({
  idPrefix,
  titleId,
  target,
  previous,
  conflictActive,
  versionMissing,
  readOnly,
  reloading,
  reloadError,
  isBusy,
  isSaving,
  canSave,
  canRemove,
  blockedFromRoute,
  hasEditableStart,
  day,
  limits,
  dateError,
  note,
  noteTooLong,
  genericError,
  removeButtonRef,
  onRetryReload,
  onDayChange,
  onNoteChange,
  onSubmit,
  onEnterRemoveConfirm,
  onClose,
}: {
  idPrefix: string
  titleId: string
  target: SegmentVersionPeriod | null
  previous: SegmentVersionPeriod | null
  conflictActive: boolean
  versionMissing: boolean
  readOnly: boolean
  reloading: boolean
  reloadError: boolean
  isBusy: boolean
  isSaving: boolean
  canSave: boolean
  canRemove: boolean
  blockedFromRoute: boolean
  hasEditableStart: boolean
  day: string
  limits: ReturnType<typeof versionEditDayLimits>
  dateError: string | null
  note: string
  noteTooLong: boolean
  genericError: string | null
  removeButtonRef: React.RefObject<HTMLButtonElement | null>
  onRetryReload: () => void
  onDayChange: (value: string) => void
  onNoteChange: (value: string) => void
  onSubmit: (e: React.FormEvent) => void
  onEnterRemoveConfirm: () => void
  onClose: () => void
}) {
  const { t } = useTranslation()
  return (
    <>
      <h2 id={titleId} className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
        {target
          ? t('segmentDetail.versions.edit.title', { position: target.position })
          : t('segmentDetail.versions.edit.titleGeneric')}
      </h2>

      <VersionEditStatusNotice
        conflictActive={conflictActive}
        versionMissing={versionMissing}
        readOnly={readOnly}
        reloading={reloading}
        reloadError={reloadError}
        onRetry={onRetryReload}
      />

      {!versionMissing && (
        <form onSubmit={onSubmit} className="space-y-4" noValidate>
          <VersionEditFormFields
            idPrefix={idPrefix}
            disabled={isBusy || readOnly}
            hasEditableStart={hasEditableStart}
            hasPrevious={previous !== null}
            day={day}
            minDay={limits.minDay}
            maxDay={limits.maxDay}
            dateError={dateError}
            note={note}
            noteTooLong={noteTooLong}
            onDayChange={onDayChange}
            onNoteChange={onNoteChange}
          />

          {blockedFromRoute && (
            <p className="text-xs text-neutral-600 dark:text-neutral-400">
              {t('segmentDetail.versions.remove.fromRoute')}
            </p>
          )}

          {genericError && (
            <p role="alert" className="text-sm text-red-600 dark:text-red-400">
              {genericError}
            </p>
          )}

          <div className="flex flex-wrap items-center justify-between gap-2 pt-1">
            {canRemove && (
              <button
                ref={removeButtonRef}
                type="button"
                onClick={onEnterRemoveConfirm}
                disabled={isBusy || reloadError}
                className={REMOVE_SECONDARY_BUTTON}
              >
                {t('segmentDetail.versions.remove.action')}
              </button>
            )}
            <div className="ml-auto flex flex-wrap justify-end gap-2">
              <button type="button" onClick={onClose} disabled={isBusy} className={CANCEL_BUTTON}>
                {t('common.cancel')}
              </button>
              <button type="submit" disabled={!canSave} className={PRIMARY_BUTTON}>
                {isSaving ? t('segmentEdit.actions.saving') : t('segmentEdit.actions.save')}
              </button>
            </div>
          </div>
        </form>
      )}

      {versionMissing && (
        <div className="flex justify-end pt-1">
          <button type="button" onClick={onClose} className={CANCEL_BUTTON}>
            {t('common.close')}
          </button>
        </div>
      )}
    </>
  )
}

function formatRemovalConfirmState(
  baseline: SnapshotData,
  target: SegmentVersionPeriod,
  previous: SegmentVersionPeriod,
  zone: string,
  language: ReturnType<typeof supportedLanguageFrom>,
  locale: string,
  t: TFunction,
) {
  const segType: SegType = isSegType(baseline.segment.segment_type) ? baseline.segment.segment_type : 'standard'
  const effectiveFrom = removalEffectiveFrom(previous, target)
  const allStarts = baseline.versions.versions.map(v => v.valid_from_at)
  const effectiveDateLabel = effectiveFrom
    ? formatVersionInstant(effectiveFrom, allStarts, { timeZone: zone, locale })
    : null
  const visibleChanges = formatVisibleSegmentChanges(target.removal?.changed ?? [], segType, language, t, 'removal')
  return { effectiveDateLabel, visibleChanges }
}

function deriveEditFormState(params: {
  baseline: SnapshotData
  target: SegmentVersionPeriod | null
  previous: SegmentVersionPeriod | null
  limits: ReturnType<typeof versionEditDayLimits>
  day: string
  initialDay: string
  note: string
  initialNote: string
  serverDateError: SegmentVersionStartErrorReason | null
  saveError: Error | null
  removeError: Error | null
  isBusy: boolean
  reloadError: boolean
  confirmingRemove: boolean
  language: ReturnType<typeof supportedLanguageFrom>
  locale: string
  t: TFunction
}) {
  const { baseline, target, previous, limits, day, initialDay, note, initialNote, serverDateError, t } = params
  const { prevStartLabel, maxBeforeEndLabel } = boundaryLabelsForEdit(
    baseline.versions.versions,
    previous,
    limits.maxBeforeEnd,
    { timeZone: limits.zone, locale: params.locale },
  )
  const hasEditableStart = target?.valid_from_at != null
  const startDayChanged = hasEditableStart && day !== initialDay
  const trimmedNote = note.trim()
  const noteChanged = trimmedNote !== initialNote.trim()
  const noteTooLong = Array.from(trimmedNote).length > MAX_VERSION_NOTE_CHARS
  const readOnly = Boolean(baseline.segment.versions_read_only) || serverDateError === 'read_only'
  const versionMissing = target === null
  const canRemove = isRemovableVersion(target, readOnly) && previous !== null
  const dateError = hasEditableStart
    ? validateEditDay(day, startDayChanged, limits, serverDateError, prevStartLabel, maxBeforeEndLabel, t)
    : null
  const genericError =
    params.saveError && !segmentVersionStartError(params.saveError) ? saveErrorText(params.saveError, t) : null
  const removeErrorTextValue = params.removeError ? removeErrorText(params.removeError, t) : null
  const canSave = !params.isBusy && !versionMissing && !readOnly && !params.reloadError && !dateError && !noteTooLong
  const canConfirmRemove = !params.isBusy && canRemove && !params.reloadError
  const showRemoveConfirm = params.confirmingRemove && target !== null && previous !== null && canRemove
  const removalConfirm = showRemoveConfirm
    ? formatRemovalConfirmState(baseline, target, previous, limits.zone, params.language, params.locale, t)
    : null

  return {
    hasEditableStart,
    startDayChanged,
    trimmedNote,
    noteChanged,
    noteTooLong,
    readOnly,
    versionMissing,
    canRemove,
    blockedFromRoute: target?.removal?.blocked_reason === 'from_route' && !readOnly,
    dateError,
    genericError,
    removeError: removeErrorTextValue,
    canSave,
    canConfirmRemove,
    showRemoveConfirm,
    removalConfirm,
  }
}

function SegmentVersionEditForm({
  segmentId,
  versionId,
  initial,
  onClose,
  onRemoved,
}: {
  segmentId: string
  versionId: string
  initial: SnapshotData
  onClose: () => void
  onRemoved?: (previousVersionId: string | null) => void
}) {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const locale = localeForLanguage(language)
  const qc = useQueryClient()
  const { addToast } = useToast()
  const askAboutZone = useZoneConfirmation()

  const idPrefix = useId()
  const titleId = `${idPrefix}-title`
  const removeSummaryId = `${idPrefix}-remove-summary`
  const removeButtonRef = useRef<HTMLButtonElement>(null)
  const restoreRemoveButtonFocus = useRef(false)

  const [baseline, setBaseline] = useState<SnapshotData>(initial)
  const { target, previous } = findVersionContext(baseline.versions.versions, versionId)
  const limits = versionEditDayLimits(previous?.valid_from_at, target?.valid_until_at)
  const { zone } = limits

  const initialDay = localDayFromISO(target?.valid_from_at, zone)
  const initialNote = target?.note ?? ''

  const [day, setDay] = useState(initialDay)
  const [note, setNote] = useState(initialNote)
  const [serverDateError, setServerDateError] = useState<SegmentVersionStartErrorReason | null>(null)
  const [conflictActive, setConflictActive] = useState(false)
  const [confirmingRemove, setConfirmingRemove] = useState(false)

  const conflictReload = useSegmentConflictReload(
    () => loadVersionEditSnapshot(segmentId),
    fresh => {
      const nextCtx = findVersionContext(fresh.versions.versions, versionId)
      // Keep user edits; refresh untouched fields from the new snapshot.
      if (day === initialDay) setDay(localDayFromISO(nextCtx.target?.valid_from_at, zone))
      if (note === initialNote) setNote(nextCtx.target?.note ?? '')
      if (!isRemovableVersion(nextCtx.target, Boolean(fresh.segment.versions_read_only)) || !nextCtx.previous) {
        setConfirmingRemove(false)
      }
      setBaseline(fresh)
    },
  )

  function handleMutationConflict() {
    setServerDateError(null)
    setConflictActive(true)
    void conflictReload.reload()
  }

  function finishMutationSuccess(titleKey: string, recalcRunId?: string) {
    addToast({
      type: 'success',
      title: t(titleKey),
      ...(recalcRunId ? { message: t('segmentEdit.toasts.recalculating') } : {}),
    })
    invalidateSegmentResults(qc)
    if (recalcRunId) void qc.invalidateQueries({ queryKey: ['active-jobs'] })
  }

  const saveMut = useMutation({
    mutationFn: (payload: UpdateSegmentVersionPayload) => updateSegmentVersion(segmentId, versionId, payload),
    onSuccess: updated => {
      finishMutationSuccess('segmentDetail.versions.toasts.saved', updated.recalculation_run_id)
      onClose()
    },
    onError: (error, payload) => {
      if (isSegmentChangedError(error)) return handleMutationConflict()
      const startError = segmentVersionStartError(error)
      if (startError) return setServerDateError(startError)
      askAboutZone(error, () => saveMut.mutate({ ...payload, privacy_zone_confirmed: true }))
    },
  })

  const removeMut = useMutation({
    mutationFn: (payload: DeleteSegmentVersionPayload) => deleteSegmentVersion(segmentId, versionId, payload),
    onSuccess: updated => {
      finishMutationSuccess('segmentDetail.versions.toasts.removed', updated.recalculation_run_id)
      if (onRemoved) onRemoved(previous?.id ?? null)
      else onClose()
    },
    onError: (error, payload) => {
      if (isSegmentChangedError(error)) return handleMutationConflict()
      if (error instanceof ApiError && error.json?.code === 'segment_versions_read_only') {
        setConfirmingRemove(false)
        return setServerDateError('read_only')
      }
      askAboutZone(error, () => removeMut.mutate({ ...payload, privacy_zone_confirmed: true }))
    },
  })

  useEffect(() => {
    if (!confirmingRemove && restoreRemoveButtonFocus.current) {
      restoreRemoveButtonFocus.current = false
      removeButtonRef.current?.focus()
    }
  }, [confirmingRemove])

  const isBusy = saveMut.isPending || removeMut.isPending || conflictReload.reloading
  const form = deriveEditFormState({
    baseline,
    target,
    previous,
    limits,
    day,
    initialDay,
    note,
    initialNote,
    serverDateError,
    saveError: saveMut.error,
    removeError: removeMut.error,
    isBusy,
    reloadError: conflictReload.reloadError,
    confirmingRemove,
    language,
    locale,
    t,
  })

  function handleSubmit(e: React.FormEvent) {
    e.preventDefault()
    if (!form.canSave) return
    if (!form.startDayChanged && !form.noteChanged) return onClose()
    setConflictActive(false)
    setServerDateError(null)
    saveMut.mutate(
      buildVersionEditPayload(baseline, form.startDayChanged, day, zone, form.noteChanged, form.trimmedNote),
    )
  }

  function enterRemoveConfirm() {
    if (!form.canConfirmRemove) return
    setConflictActive(false)
    saveMut.reset()
    removeMut.reset()
    setConfirmingRemove(true)
  }

  function exitRemoveConfirm() {
    if (isBusy) return
    removeMut.reset()
    restoreRemoveButtonFocus.current = true
    setConfirmingRemove(false)
  }

  function handleConfirmRemove() {
    if (!form.canConfirmRemove) return
    setConflictActive(false)
    removeMut.mutate({ state: baseline.state })
  }

  function handleDialogClose() {
    if (isBusy) return
    if (form.showRemoveConfirm) return exitRemoveConfirm()
    onClose()
  }

  return (
    <ModalShell
      onClose={handleDialogClose}
      maxWidth="max-w-md"
      className="mx-3 w-full min-w-0 max-h-[90dvh] overflow-y-auto space-y-4"
      ariaLabelledBy={titleId}
      ariaDescribedBy={form.showRemoveConfirm ? removeSummaryId : undefined}
    >
      {form.removalConfirm && target && previous ? (
        <VersionRemovalConfirmView
          idPrefix={idPrefix}
          titleId={titleId}
          summaryId={removeSummaryId}
          target={target}
          previous={previous}
          effectiveDateLabel={form.removalConfirm.effectiveDateLabel}
          visibleChanges={form.removalConfirm.visibleChanges}
          hasUnsavedEdits={form.startDayChanged || form.noteChanged}
          conflictActive={conflictActive}
          reloading={conflictReload.reloading}
          reloadError={conflictReload.reloadError}
          isPending={removeMut.isPending}
          canConfirm={form.canConfirmRemove}
          errorText={form.removeError}
          onRetryReload={() => void conflictReload.reload()}
          onBack={exitRemoveConfirm}
          onConfirm={handleConfirmRemove}
        />
      ) : (
        <VersionEditView
          idPrefix={idPrefix}
          titleId={titleId}
          target={target}
          previous={previous}
          conflictActive={conflictActive}
          versionMissing={form.versionMissing}
          readOnly={form.readOnly}
          reloading={conflictReload.reloading}
          reloadError={conflictReload.reloadError}
          isBusy={isBusy}
          isSaving={saveMut.isPending}
          canSave={form.canSave}
          canRemove={form.canRemove}
          blockedFromRoute={form.blockedFromRoute}
          hasEditableStart={form.hasEditableStart}
          day={day}
          limits={limits}
          dateError={form.dateError}
          note={note}
          noteTooLong={form.noteTooLong}
          genericError={form.genericError}
          removeButtonRef={removeButtonRef}
          onRetryReload={() => void conflictReload.reload()}
          onDayChange={value => {
            setDay(value)
            setServerDateError(null)
          }}
          onNoteChange={setNote}
          onSubmit={handleSubmit}
          onEnterRemoveConfirm={enterRemoveConfirm}
          onClose={onClose}
        />
      )}
    </ModalShell>
  )
}
