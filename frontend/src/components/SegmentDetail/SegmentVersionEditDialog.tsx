import { useId, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import type { TFunction } from 'i18next'
import {
  fetchSegment,
  fetchSegmentVersions,
  updateSegmentVersion,
  type Segment,
  type SegmentVersionPeriod,
  type SegmentVersions,
  type UpdateSegmentVersionPayload,
} from '@/api/segments'
import { ModalShell } from '@/components/ui/ModalShell'
import { Spinner } from '@/components/ui/Spinner'
import { ConflictNoticeBanner } from '@/components/segment-editor/ConflictNoticeBanner'
import {
  MAX_VERSION_NOTE_CHARS,
  segmentVersionStartError,
  VERSION_DATE_RE,
  type SegmentVersionStartErrorReason,
} from '@/components/segment-editor/SegmentChangeQuestion'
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
  'cursor-pointer px-3 py-1.5 text-sm border border-neutral-300 dark:border-neutral-700 rounded-lg text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 disabled:opacity-50 disabled:cursor-not-allowed'
const PRIMARY_BUTTON =
  'cursor-pointer px-4 py-1.5 text-sm font-medium bg-accent-DEFAULT rounded-lg text-white hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed'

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

export function SegmentVersionEditDialog({ segmentId, versionId, onClose }: Props) {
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
    <SegmentVersionEditForm segmentId={segmentId} versionId={versionId} initial={snapshot.data} onClose={onClose} />
  )
}

function conflictBannerMessage(versionMissing: boolean, readOnly: boolean, t: TFunction): string | undefined {
  if (versionMissing) return t('segmentDetail.versions.edit.missingVersion')
  if (readOnly) return t('segmentDetail.versions.edit.readOnlyAfterConflict')
  return undefined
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
        <textarea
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
  if (versionMissing) {
    return (
      <p role="alert" className="text-sm text-amber-800 dark:text-amber-200">
        {t('segmentDetail.versions.edit.missingVersion')}
      </p>
    )
  }
  if (readOnly) {
    return (
      <p role="alert" className="text-sm text-amber-800 dark:text-amber-200">
        {t('segmentDetail.versions.edit.readOnlyAfterConflict')}
      </p>
    )
  }
  return null
}

function SegmentVersionEditForm({
  segmentId,
  versionId,
  initial,
  onClose,
}: {
  segmentId: string
  versionId: string
  initial: SnapshotData
  onClose: () => void
}) {
  const { t, i18n } = useTranslation()
  const locale = localeForLanguage(supportedLanguageFrom(i18n.language))
  const qc = useQueryClient()
  const { addToast } = useToast()
  const askAboutZone = useZoneConfirmation()

  const idPrefix = useId()
  const titleId = `${idPrefix}-title`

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

  const conflictReload = useSegmentConflictReload(
    () => loadVersionEditSnapshot(segmentId),
    fresh => {
      const nextCtx = findVersionContext(fresh.versions.versions, versionId)
      // Keep user edits; refresh untouched fields from the new snapshot.
      if (day === initialDay) setDay(localDayFromISO(nextCtx.target?.valid_from_at, zone))
      if (note === initialNote) setNote(nextCtx.target?.note ?? '')
      setBaseline(fresh)
    },
  )

  const saveMut = useMutation({
    mutationFn: (payload: UpdateSegmentVersionPayload) => updateSegmentVersion(segmentId, versionId, payload),
    onSuccess: updated => {
      addToast({
        type: 'success',
        title: t('segmentDetail.versions.toasts.saved'),
        ...(updated.recalculation_run_id ? { message: t('segmentEdit.toasts.recalculating') } : {}),
      })
      invalidateSegmentResults(qc)
      onClose()
    },
    onError: (error, payload) => {
      if (isSegmentChangedError(error)) {
        setServerDateError(null)
        setConflictActive(true)
        void conflictReload.reload()
        return
      }
      const startError = segmentVersionStartError(error)
      if (startError) {
        setServerDateError(startError)
        return
      }
      askAboutZone(error, () => saveMut.mutate({ ...payload, privacy_zone_confirmed: true }))
    },
  })

  const { prevStartLabel, maxBeforeEndLabel } = boundaryLabelsForEdit(
    baseline.versions.versions,
    previous,
    limits.maxBeforeEnd,
    {
      timeZone: zone,
      locale,
    },
  )
  const hasEditableStart = target?.valid_from_at != null
  const startDayChanged = hasEditableStart && day !== initialDay
  const trimmedNote = note.trim()
  const noteChanged = trimmedNote !== initialNote.trim()
  const noteTooLong = Array.from(trimmedNote).length > MAX_VERSION_NOTE_CHARS
  const readOnly = Boolean(baseline.segment.versions_read_only) || serverDateError === 'read_only'
  const versionMissing = target === null

  const dateError = hasEditableStart
    ? validateEditDay(day, startDayChanged, limits, serverDateError, prevStartLabel, maxBeforeEndLabel, t)
    : null
  const genericError =
    saveMut.error && !segmentVersionStartError(saveMut.error) ? saveErrorText(saveMut.error, t) : null

  const isBusy = saveMut.isPending || conflictReload.reloading
  const canSave = !isBusy && !versionMissing && !readOnly && !conflictReload.reloadError && !dateError && !noteTooLong

  function handleSubmit(e: React.FormEvent) {
    e.preventDefault()
    if (!canSave) return
    if (!startDayChanged && !noteChanged) {
      onClose()
      return
    }
    setConflictActive(false)
    setServerDateError(null)
    saveMut.mutate(buildVersionEditPayload(baseline, startDayChanged, day, zone, noteChanged, trimmedNote))
  }

  return (
    <ModalShell
      onClose={isBusy ? () => {} : onClose}
      maxWidth="max-w-md"
      className="mx-3 w-full min-w-0 max-h-[90dvh] overflow-y-auto space-y-4"
      ariaLabelledBy={titleId}
    >
      <h2 id={titleId} className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
        {target
          ? t('segmentDetail.versions.edit.title', { position: target.position })
          : t('segmentDetail.versions.edit.titleGeneric')}
      </h2>

      <VersionEditStatusNotice
        conflictActive={conflictActive}
        versionMissing={versionMissing}
        readOnly={readOnly}
        reloading={conflictReload.reloading}
        reloadError={conflictReload.reloadError}
        onRetry={() => void conflictReload.reload()}
      />

      {!versionMissing && (
        <form onSubmit={handleSubmit} className="space-y-4" noValidate>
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
            onDayChange={value => {
              setDay(value)
              setServerDateError(null)
            }}
            onNoteChange={setNote}
          />

          {genericError && (
            <p role="alert" className="text-sm text-red-600 dark:text-red-400">
              {genericError}
            </p>
          )}

          <div className="flex flex-wrap justify-end gap-2 pt-1">
            <button type="button" onClick={onClose} disabled={isBusy} className={CANCEL_BUTTON}>
              {t('common.cancel')}
            </button>
            <button type="submit" disabled={!canSave} className={PRIMARY_BUTTON}>
              {saveMut.isPending ? t('segmentEdit.actions.saving') : t('segmentEdit.actions.save')}
            </button>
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
    </ModalShell>
  )
}
