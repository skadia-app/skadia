import { useEffect, useId, useMemo, useRef, useState, type ReactNode } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import type { TFunction } from 'i18next'
import { AlertTriangle } from 'lucide-react'
import {
  fetchSegment,
  isImportedLift,
  updateSegment,
  reverseSegment,
  type Segment,
  type SegmentVersionChange,
  type SegmentVisibility,
  type UpdateSegmentPayload,
} from '@/api/segments'
import { getMe } from '@/api/auth'
import { ApiError, refusalDetail } from '@/api/client'
import { isPublishPrivacyConfirmationError } from '@/lib/segmentPrivacyConfirmation'
import { Spinner } from '@/components/ui/Spinner'
import { ModalShell } from '@/components/ui/ModalShell'
import { AUTH_INPUT_CLASS } from '@/pages/auth/styles'
import { useModal } from '@/lib/modal'
import { useToast } from '@/lib/toast'
import { invalidateSegmentResults } from '@/lib/valueCheckInvalidation'
import { useCapabilities } from '@/hooks/useCapabilities'
import { usePublishSegment } from '@/hooks/usePublishSegment'
import { useZoneConfirmation } from '@/hooks/useZoneConfirmation'
import { featureAvailable } from '@/lib/deploymentCapabilities'
import { formatList } from '@/lib/format'
import { formatVersionInstant, versionDayLimits } from '@/lib/segmentVersionPeriod'
import { cn } from '@/lib/utils'

// Shared Components
import { DifficultySelects } from './segment-editor/DifficultySelects'
import { SurfaceDropdown } from './segment-editor/SurfaceDropdown'
import { DifficultyColorPicker } from './segment-editor/DifficultyColorPicker'
import { ClimbTypePills } from './segment-editor/ClimbTypePills'
import { MapPreview } from './segment-editor/MapPreview'
import { SportCategoryChips } from './segment-editor/SportCategoryChips'
import {
  FIELD_LABELS,
  nextSegmentChangeDraft,
  SegmentChangeQuestion,
  segmentChangeRefusal,
  segmentVersionStartError,
  type SegmentChangeDraft,
  type SegmentChangeRefusal,
  type SegmentVersionStartErrorReason,
} from './segment-editor/SegmentChangeQuestion'
import {
  acceptsClimb,
  describeManualChanges,
  editDefaults,
  editDetailValues,
  keepOrAdopt,
  isClimbType,
  isSegType,
  mergeSegmentEdits,
  predicatesToKeys,
  type ConflictDetails,
} from './segment-editor/segmentEdits'
import { selectableSegmentTypes, type ClimbType, type SegType } from './segment-editor/constants'
import { Pill } from './ui/Pill'
import { useSportSelectionByType } from './segment-editor/useSportSelectionByType'
import { SPORT_DEFS, sportLabel } from '@/lib/sportTaxonomy'
import { isSupportedLanguage, FALLBACK_LANGUAGE } from '@/i18n/languages'
import {
  buildExistingSegmentSportPatch,
  changedFields,
  segmentAccessPatch,
  segmentMetaPatch,
} from './segment-editor/segmentSave'
import VisibilityAccessField from './target-objects/VisibilityAccessField'

interface SaveRequest {
  payload: UpdateSegmentPayload
  publish: boolean
}

interface QuestionState extends SaveRequest {
  refusal: SegmentChangeRefusal
  manualOnly: boolean
}

interface Props {
  segment: Segment
  onClose: () => void
  /** Starts at the question who may see the segment. */
  focusVisibility?: boolean
}

function isSegmentChangedError(error: unknown): boolean {
  return error instanceof ApiError && error.status === 409 && error.json?.code === 'segment_changed'
}

function swappedClimbTypeOnReverse(
  segment: Pick<Segment, 'segment_type' | 'climb_type'>,
): { from: 'bergauf' | 'bergab'; to: 'bergauf' | 'bergab' } | null {
  if (segment.segment_type === 'lift') return null
  if (segment.climb_type === 'bergauf') return { from: 'bergauf', to: 'bergab' }
  if (segment.climb_type === 'bergab') return { from: 'bergab', to: 'bergauf' }
  return null
}

/** An admin may only withdraw the segment of someone else. */
function withdrawOptions(current: SegmentVisibility): SegmentVisibility[] {
  return current === 'private' ? ['private'] : ['private', current]
}

/** null when the server only asks something or reports a handled conflict: that is no generic error. */
function saveErrorText(error: Error, t: TFunction): string | null {
  if (isPublishPrivacyConfirmationError(error) || segmentChangeRefusal(error) || isSegmentChangedError(error)) {
    return null
  }
  if (error instanceof ApiError) {
    if (error.json?.code === 'segment_settings_owner_only') return t('segmentEdit.settingsLocked')
    if (error.status === 403) return t('segmentEdit.errors.forbidden')
    if (error.status === 404) return t('segmentDetail.notFound')
  }
  const detail = refusalDetail(error)
  return detail ? t('segmentEdit.errors.saveWithDetail', { detail }) : t('segmentEdit.errors.save')
}

function ConflictNoticeBanner({
  details,
  reloading,
  reloadError,
  onRetry,
}: {
  details: ConflictDetails
  reloading: boolean
  reloadError: boolean
  onRetry: () => void
}) {
  const { t } = useTranslation()
  const notice = useRef<HTMLDivElement>(null)
  useEffect(() => notice.current?.focus(), [])
  return (
    <div
      ref={notice}
      tabIndex={-1}
      role="alert"
      className="flex items-start gap-2 rounded-lg border border-amber-200 bg-amber-50 px-3 py-2 text-sm text-amber-800 dark:border-amber-800 dark:bg-amber-950/30 dark:text-amber-200"
    >
      <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0" aria-hidden />
      <div className="min-w-0 flex-1 space-y-1">
        <p className="font-medium">{t('segmentEdit.conflict.title')}</p>
        {reloading ? (
          <p className="flex items-center gap-1.5 text-xs">
            <Spinner />
            {t('common.loading')}
          </p>
        ) : reloadError ? (
          <div className="flex flex-wrap items-center gap-2 text-xs">
            <span>{t('segmentEdit.conflict.reloadFailed')}</span>
            <button
              type="button"
              onClick={onRetry}
              className="cursor-pointer font-medium text-accent-DEFAULT hover:underline"
            >
              {t('common.retry')}
            </button>
          </div>
        ) : (
          <div className="space-y-1 text-xs">
            {details.start && (
              <p>
                {t('segmentEdit.conflict.newStart', {
                  date: formatVersionInstant(details.start, [], { alwaysShowTime: true }),
                })}
              </p>
            )}
            {details.start === null && <p>{t('segmentEdit.conflict.fromBeginning')}</p>}
            {details.resetVersion && (
              <p>{t('segmentEdit.conflict.resetVersion', { field: t('segmentEdit.fields.newVersion') })}</p>
            )}
            <p>{t('segmentEdit.conflict.keptEdits')}</p>
            {details.dropped?.length ? (
              <p>
                {t('segmentEdit.conflict.dropped', {
                  fields: formatList(details.dropped.map(key => t(FIELD_LABELS[key]))),
                })}
              </p>
            ) : null}
          </div>
        )}
      </div>
    </div>
  )
}

function NewVersionCheckbox({
  checked,
  disabled,
  startedToday,
  onChange,
}: {
  checked: boolean
  disabled: boolean
  startedToday: boolean
  onChange: (checked: boolean) => void
}) {
  const { t } = useTranslation()
  return (
    <label className={cn('flex items-start gap-3', disabled ? 'opacity-50' : 'cursor-pointer')}>
      <input
        type="checkbox"
        checked={checked && !startedToday}
        onChange={e => onChange(e.target.checked)}
        disabled={disabled}
        className="mt-0.5 rounded border-neutral-400 dark:border-neutral-600 accent-accent-DEFAULT"
      />
      <span className="text-sm text-neutral-700 dark:text-neutral-300">
        {t('segmentEdit.fields.newVersion')}
        <span className="block text-xs text-neutral-500 dark:text-neutral-400 mt-0.5">
          {startedToday ? t('segmentEdit.fields.newVersionStartedToday') : t('segmentEdit.fields.newVersionHint')}
        </span>
      </span>
    </label>
  )
}

const CANCEL_BUTTON =
  'cursor-pointer px-3 py-1.5 text-sm border border-neutral-300 dark:border-neutral-700 rounded-lg text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 disabled:opacity-50 disabled:cursor-not-allowed'
const PRIMARY_BUTTON =
  'cursor-pointer px-4 py-1.5 text-sm bg-accent-DEFAULT rounded-lg text-white hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed'

function SegmentEditShell({ onClose, children }: { onClose: () => void; children: ReactNode }) {
  const { t } = useTranslation()
  const title = useId()
  return (
    <ModalShell
      onClose={onClose}
      maxWidth="max-w-md"
      className="mx-3 w-full min-w-0 max-h-[90dvh] overflow-y-auto space-y-4"
      ariaLabelledBy={title}
    >
      <h2 id={title} className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
        {t('segmentEdit.title')}
      </h2>
      {children}
    </ModalShell>
  )
}

export default function SegmentEditModal(props: Props) {
  const { t } = useTranslation()
  const opening = useId()
  const [revision, setRevision] = useState(0)
  const id = props.segment.id
  // Each opening gets its own snapshot. Background refreshes of the detail
  // page must never give an already open form a newer token.
  const snapshot = useQuery({
    queryKey: ['segment', id, 'edit', opening, revision],
    queryFn: () => fetchSegment(id, { includeGeoJSON: true }),
    staleTime: 'static',
    gcTime: 0,
    retry: false,
  })

  if (!snapshot.data) {
    return (
      <SegmentEditShell onClose={props.onClose}>
        {snapshot.isError ? (
          <p role="alert" className="text-sm text-red-600 dark:text-red-400">
            {t('common.viewLoadError')}
          </p>
        ) : (
          <p role="status" className="flex items-center gap-2 text-sm">
            <Spinner />
            {t('common.loading')}
          </p>
        )}
        <div className="flex flex-wrap justify-end gap-2 whitespace-nowrap">
          <button type="button" className={CANCEL_BUTTON} onClick={props.onClose}>
            {t('common.cancel')}
          </button>
          {snapshot.isError && (
            <button type="button" className={PRIMARY_BUTTON} onClick={() => snapshot.refetch()}>
              {t('common.retry')}
            </button>
          )}
        </div>
      </SegmentEditShell>
    )
  }
  return (
    <SegmentEditForm
      key={id + ':' + revision}
      {...props}
      segment={snapshot.data}
      onReverseConflict={() => setRevision(n => n + 1)}
    />
  )
}

function SegmentEditForm({
  segment: initialSegment,
  onClose,
  focusVisibility,
  onReverseConflict,
}: Props & { onReverseConflict: () => void }) {
  const visibilityRef = useRef<HTMLDivElement>(null)
  const qc = useQueryClient()
  const { t, i18n } = useTranslation()
  const language = isSupportedLanguage(i18n.language) ? i18n.language : FALLBACK_LANGUAGE

  // Baseline snapshot of the open form; updated in place on save conflicts so
  // user edits survive alongside freshly loaded values and edit state.
  const [baseline, setBaseline] = useState<Segment>(initialSegment)
  const isCheckpointCourse = baseline.course_kind === 'checkpoint_sequence'
  const allSportTypes = useMemo(
    () =>
      SPORT_DEFS.map(s => ({
        key: s.sportType,
        label: sportLabel(s.sportType, undefined, { language }),
        category: s.categoryKey,
      })),
    [language],
  )

  const initial = editDefaults(baseline)
  const [name, setName] = useState(initialSegment.name)
  const [description, setDescription] = useState(initial.description)
  const initialDetails = editDetailValues(baseline.segment_type_meta)
  const [diffColor, setDiffColor] = useState(initialDetails.diffColor)
  const [sacScale, setSacScale] = useState(initialDetails.sacScale)
  const [mtbScale, setMtbScale] = useState(initialDetails.mtbScale)
  const [surface, setSurface] = useState(initialDetails.surface)
  const [newVersion, setNewVersion] = useState(false)

  const [question, setQuestion] = useState<QuestionState | null>(null)
  const [questionDraft, setQuestionDraft] = useState<SegmentChangeDraft | null>(null)
  const [serverDateError, setServerDateError] = useState<SegmentVersionStartErrorReason | null>(null)

  const [conflictNotice, setConflictNotice] = useState<ConflictDetails | null>(null)
  const [reloadingConflict, setReloadingConflict] = useState(false)
  const [conflictReloadError, setConflictReloadError] = useState(false)

  const rawInitialClimbType = baseline.climb_type
  const initialClimbTypeSupported = isClimbType(rawInitialClimbType)
  const [climbType, setClimbType] = useState<ClimbType>(initial.climbType)
  const [climbTypeTouched, setClimbTypeTouched] = useState(false)

  const [visibility, setVisibility] = useState<SegmentVisibility>(initialSegment.visibility)
  const [accessScopeId, setAccessScopeId] = useState<string | null>(initial.accessScopeId)
  const [bidirectional, setBidirectional] = useState(initial.bidirectional)
  const rawInitialSegType = baseline.segment_type
  const initialSegTypeSupported = isSegType(rawInitialSegType)
  const initialSegType = initial.segType
  const [segType, setSegType] = useState<SegType>(initialSegType)
  const [segmentTypeTouched, setSegmentTypeTouched] = useState(false)
  const storedSportTypes = predicatesToKeys(baseline.allowed_predicates)
  const sports = useSportSelectionByType(storedSportTypes, initialSegType, segType)
  const { startedToday } = versionDayLimits(baseline.current_version_valid_from_at)
  const canVersion = !isCheckpointCourse && !isImportedLift(baseline) && !baseline.versions_read_only

  /**
   * Leaves the direction alone: a correction would take efforts away. Details and sports that do not apply to the new
   * type are only hidden and not saved, so they are back when the user returns to the first type.
   */
  function handleSegTypeChange(newType: SegType) {
    setSegmentTypeTouched(true)
    setSegType(newType)
    setDiffColor(newType === initialSegType ? initialDetails.diffColor : null)
  }

  const { openModal } = useModal()
  const { addToast, clearGroup } = useToast()
  const { askToPublish, canPublish } = usePublishSegment()
  const askAboutZone = useZoneConfirmation()
  const { data: capabilities } = useCapabilities()
  const segmentPublishAvailable = featureAvailable(capabilities, 'segment_publish')

  // Only the publish endpoint makes a segment public.
  const publishes = segmentPublishAvailable && baseline.visibility !== 'public' && visibility === 'public'

  const { data: me } = useQuery({ queryKey: ['me'], queryFn: getMe, staleTime: 60_000 })
  // An admin may correct the details of someone else's segment, but not what decides about efforts.
  const settingsLocked = baseline.created_by !== me?.user_id

  /** Merges a freshly fetched segment snapshot onto the open form, preserving every field the user edited. */
  function mergeFreshSegment(next: Segment) {
    const local = buildPayload()
    const { fresh, meta, retained, conflict } = mergeSegmentEdits(baseline, next, local, newVersion)
    setConflictNotice(conflict)
    setName(keepOrAdopt(name, baseline.name, next.name))
    setDescription(keepOrAdopt(description, initial.description, fresh.description))
    const details = editDetailValues(meta)
    setSurface(details.surface)
    setSacScale(details.sacScale)
    setMtbScale(details.mtbScale)
    setDiffColor(details.diffColor)
    setBidirectional(local.bidirectional ?? fresh.bidirectional)
    if (local.climb_type === undefined || conflict.dropped.includes('climb_type')) {
      setClimbType(fresh.climbType)
      setClimbTypeTouched(false)
    }
    if (local.segment_type === undefined) {
      sports.rebase(fresh.segType, retained)
      setSegType(fresh.segType)
      setSegmentTypeTouched(false)
    }
    if (!publishes && local.visibility === undefined) {
      setVisibility(next.visibility)
      setAccessScopeId(fresh.accessScopeId)
    }
    if (conflict.resetVersion) {
      setNewVersion(false)
    }
    setBaseline(next)
  }

  async function reloadAfterSaveConflict() {
    setQuestion(null)
    setQuestionDraft(null)
    setServerDateError(null)
    setConflictNotice({})
    setConflictReloadError(false)
    invalidateSegmentResults(qc)
    setReloadingConflict(true)
    try {
      const fresh = await fetchSegment(baseline.id, { includeGeoJSON: true })
      mergeFreshSegment(fresh)
    } catch {
      setConflictReloadError(true)
    } finally {
      setReloadingConflict(false)
    }
  }

  /** Contains only what the user changed: the server asks what a change of the settings means. */
  function buildPayload(): UpdateSegmentPayload {
    const payload: UpdateSegmentPayload = {
      ...changedFields(
        { name: baseline.name, description: initial.description },
        { name: name.trim(), description: description.trim() },
      ),
      ...(publishes ? {} : segmentAccessPatch(baseline, visibility, accessScopeId)),
    }
    if (isCheckpointCourse) return payload

    const typeKnown = initialSegTypeSupported || segmentTypeTouched
    const climbTypeKnown = initialClimbTypeSupported || climbTypeTouched || segType !== initialSegType
    return {
      ...payload,
      ...buildExistingSegmentSportPatch({
        segType,
        initialSegType,
        selection: sports.selection,
        initialAllowedPredicates: baseline.allowed_predicates,
        touched: sports.touched,
      }),
      ...segmentMetaPatch(segType, initialSegType, baseline.segment_type_meta, {
        sac_scale: sacScale,
        mtb_scale: mtbScale,
        surface,
        difficulty_color: diffColor,
      }),
      ...changedFields(
        {
          segment_type: rawInitialSegType,
          climb_type: rawInitialClimbType,
          bidirectional: initial.bidirectional,
        },
        {
          segment_type: typeKnown ? segType : rawInitialSegType,
          climb_type: climbTypeKnown ? (segType === 'lap' ? 'standard' : climbType) : rawInitialClimbType,
          bidirectional,
        },
      ),
    }
  }

  /** Publishing starts when the other changes are saved and the dialog is closed. */
  function finish(publish: boolean) {
    setQuestion(null)
    onClose()
    if (publish) askToPublish(baseline)
  }

  const saveMut = useMutation({
    mutationFn: ({ payload }: SaveRequest) => updateSegment(baseline.id, payload),
    onSuccess: (updated, { publish }) => {
      addToast({
        type: 'success',
        title: t('segmentEdit.toasts.updated'),
        ...(updated.recalculation_run_id ? { message: t('segmentEdit.toasts.recalculating') } : {}),
      })
      invalidateSegmentResults(qc)
      finish(publish)
    },
    onError: (error, { payload, publish }) => {
      if (isSegmentChangedError(error)) {
        void reloadAfterSaveConflict()
        return
      }
      const startError = segmentVersionStartError(error)
      if (startError && question) {
        setServerDateError(startError)
        return
      }
      const refusal = segmentChangeRefusal(error)
      if (refusal) {
        setServerDateError(null)
        setQuestion({ refusal, payload, publish, manualOnly: false })
        setQuestionDraft(prev => nextSegmentChangeDraft(prev, refusal.comparableDefault, false))
        return
      }
      if (isPublishPrivacyConfirmationError(error)) {
        setQuestion(null)
        askAboutZone(error, () => saveMut.mutate({ payload: { ...payload, privacy_zone_confirmed: true }, publish }))
      }
    },
  })

  function withState(payload: UpdateSegmentPayload, stateOverride?: string): UpdateSegmentPayload {
    const state = stateOverride ?? baseline.state
    const needsState = Object.keys(payload).some(key => key !== 'name' && key !== 'description')
    return needsState && state ? { ...payload, state } : payload
  }

  function handleSave() {
    setConflictNotice(null)
    setServerDateError(null)
    const payload = buildPayload()
    if (newVersion && !startedToday && canVersion) {
      const refusal: SegmentChangeRefusal = {
        changed: describeManualChanges(baseline, payload),
        versions: 1,
        state: baseline.state,
        comparableDefault: false,
        currentVersionValidFromAt: baseline.current_version_valid_from_at ?? null,
        versionsReadOnly: baseline.versions_read_only,
      }
      setQuestion({ refusal, payload, publish: publishes, manualOnly: true })
      setQuestionDraft(prev => nextSegmentChangeDraft(prev, false, true))
      return
    }
    if (Object.keys(payload).length === 0) finish(publishes)
    else saveMut.mutate({ payload: withState(payload), publish: publishes })
  }

  function answerQuestion(change: SegmentVersionChange) {
    if (!question) return
    setServerDateError(null)
    saveMut.mutate({
      payload: withState({ ...question.payload, version_change: change }, question.refusal.state),
      publish: question.publish,
    })
  }

  const conflictGroup = `segment-reverse-${baseline.id}`
  const reverseMutation = useMutation({
    onMutate: () => clearGroup(conflictGroup),
    mutationFn: (state: string) => reverseSegment(baseline.id, state),
    onSuccess: () => {
      addToast({
        type: 'success',
        title: t('segmentEdit.toasts.reversedTitle'),
        message: t('segmentEdit.toasts.reversedMessage'),
      })
      invalidateSegmentResults(qc)
      onClose()
    },
    onError: error => {
      if (isSegmentChangedError(error)) {
        addToast({
          type: 'error',
          title: t('segmentEdit.toasts.changed'),
          message: t('segmentEdit.toasts.changedMessage'),
          group: conflictGroup,
          duration: 0,
        })
        invalidateSegmentResults(qc)
        onReverseConflict()
        return
      }
      addToast({ type: 'error', title: t('segmentEdit.toasts.reverseFailed'), duration: 0 })
    },
  })

  useEffect(() => {
    if (focusVisibility) visibilityRef.current?.querySelector('select')?.focus()
  }, [focusVisibility])

  const errorText = saveMut.error ? saveErrorText(saveMut.error, t) : null

  // A request that runs cannot be taken back, so the dialog stays until it ends.
  const isSaving = saveMut.isPending || reverseMutation.isPending || reloadingConflict
  function handleClose() {
    if (!isSaving) onClose()
  }

  function handleReverse() {
    const state = baseline.state
    if (!state) return
    const swap = swappedClimbTypeOnReverse(baseline)
    const effortMsg = swap
      ? t(
          baseline.effort_count > 0
            ? 'segmentEdit.modals.reverseWithEffortsAndSwap'
            : 'segmentEdit.modals.reverseMessageAndSwap',
          {
            from: t(`segmentDetail.climbTypes.${swap.from}`),
            to: t(`segmentDetail.climbTypes.${swap.to}`),
          },
        )
      : baseline.effort_count > 0
        ? t('segmentEdit.modals.reverseWithEfforts')
        : t('segmentEdit.modals.reverseMessage')
    openModal({
      title: t('segmentEdit.modals.reverseTitle'),
      message: effortMsg,
      buttons: [
        { label: t('common.cancel'), variant: 'default', onClick: () => {} },
        {
          label: t('segmentEdit.actions.reverse'),
          variant: 'destructive',
          onClick: () => reverseMutation.mutate(state),
        },
      ],
    })
  }

  return (
    <>
      <SegmentEditShell onClose={handleClose}>
        {conflictNotice && (
          <ConflictNoticeBanner
            details={conflictNotice}
            reloading={reloadingConflict}
            reloadError={conflictReloadError}
            onRetry={() => void reloadAfterSaveConflict()}
          />
        )}

        {/* Map Preview */}
        <MapPreview
          geojsonTrack={baseline.track_geojson || ''}
          height="160px"
          className="mb-2 rounded-lg overflow-hidden border border-neutral-200 dark:border-neutral-800"
        />

        <fieldset disabled={isSaving} className="min-w-0 space-y-4">
          <input
            aria-label={t('segmentEdit.fields.name')}
            value={name}
            onChange={e => setName(e.target.value)}
            placeholder={t('segmentEdit.fields.name')}
            className={AUTH_INPUT_CLASS}
          />

          <textarea
            aria-label={t('segmentEdit.fields.description')}
            value={description}
            onChange={e => setDescription(e.target.value)}
            placeholder={t('segmentEdit.fields.description')}
            rows={2}
            className={`${AUTH_INPUT_CLASS} resize-none`}
          />

          {isCheckpointCourse && (
            <p className="rounded-lg border border-neutral-200 bg-neutral-50 px-3 py-2 text-xs text-neutral-600 dark:border-neutral-700 dark:bg-neutral-800 dark:text-neutral-300">
              {t('segmentEdit.checkpointGeometryLocked')}
            </p>
          )}

          {!isCheckpointCourse && me && settingsLocked && (
            <p className="rounded-lg border border-neutral-200 bg-neutral-50 px-3 py-2 text-xs text-neutral-600 dark:border-neutral-700 dark:bg-neutral-800 dark:text-neutral-300">
              {t('segmentEdit.settingsLocked')}
            </p>
          )}

          {/* Segment type picker */}
          {!isCheckpointCourse && (
            <div className="space-y-1.5">
              <label className="text-[11px] font-semibold tracking-wider text-neutral-500 dark:text-neutral-400 uppercase">
                {t('segmentEdit.fields.segmentType')}
              </label>
              <div
                className="flex flex-wrap gap-1.5"
                role="radiogroup"
                aria-label={t('segmentEdit.fields.segmentType')}
              >
                {selectableSegmentTypes(initialSegType === 'lap').map(type => (
                  <Pill
                    key={type}
                    active={segType === type}
                    onClick={() => handleSegTypeChange(type)}
                    role="radio"
                    ariaChecked={segType === type}
                    disabled={settingsLocked}
                  >
                    {t(`segmentDetail.types.${type}`)}
                  </Pill>
                ))}
              </div>
            </div>
          )}

          {!isCheckpointCourse && (
            <div className="space-y-4">
              <DifficultySelects
                segType={segType}
                sacScale={sacScale}
                mtbScale={mtbScale}
                onChange={(f, v) => (f === 'sac' ? setSacScale(v) : setMtbScale(v))}
              />

              <SurfaceDropdown segType={segType} value={surface} onChange={setSurface} />

              <DifficultyColorPicker segType={segType} value={diffColor} onChange={setDiffColor} />
            </div>
          )}

          <div className="space-y-3">
            {!isCheckpointCourse && acceptsClimb(segType) && (
              <div className="space-y-1.5">
                <label className="text-[11px] font-semibold tracking-wider text-neutral-500 dark:text-neutral-400 uppercase">
                  {t('segmentEdit.fields.climbType')}
                </label>
                <ClimbTypePills
                  segType={segType}
                  value={climbType}
                  onChange={value => {
                    setClimbTypeTouched(true)
                    setClimbType(value)
                  }}
                />
              </div>
            )}

            {/* Bidirectional toggle — only shown for non-lap segments (lap = closed loop) */}
            {!isCheckpointCourse && segType !== 'lap' && (
              <label className={cn('flex items-center gap-2', settingsLocked ? 'opacity-50' : 'cursor-pointer')}>
                <input
                  type="checkbox"
                  checked={bidirectional}
                  onChange={e => setBidirectional(e.target.checked)}
                  disabled={settingsLocked}
                  className="rounded border-neutral-400 dark:border-neutral-600 accent-accent-DEFAULT"
                />
                <span className="text-sm text-neutral-700 dark:text-neutral-300">
                  {t('segmentEdit.fields.bidirectional')}
                </span>
              </label>
            )}
          </div>

          {/* This dialog cannot create a new version of a checkpoint course. */}
          {!isCheckpointCourse && (
            <fieldset disabled={settingsLocked} className={cn('min-w-0 space-y-1.5', settingsLocked && 'opacity-50')}>
              <label className="text-[11px] font-semibold tracking-wider text-neutral-500 dark:text-neutral-400 uppercase">
                {t('segmentEdit.fields.allowedSports')}
              </label>
              <SportCategoryChips
                segType={segType}
                activeTypes={sports.selection}
                onToggleCategory={sports.toggleCategory}
                onSetAll={sports.chooseAll}
                availableSportTypes={allSportTypes}
                showDetailPicker
                onToggleSportType={sports.toggleSport}
              />
            </fieldset>
          )}

          <div ref={visibilityRef} className="space-y-2">
            <VisibilityAccessField
              visibility={visibility}
              accessScopeId={accessScopeId}
              options={canPublish(baseline) ? undefined : withdrawOptions(baseline.visibility)}
              onChange={next => {
                setVisibility(next.visibility as SegmentVisibility)
                setAccessScopeId(next.access_scope_id ?? null)
              }}
            />
            {publishes && <p className="text-xs text-amber-600 dark:text-amber-400">{t('segmentEdit.publishHint')}</p>}
          </div>

          {canVersion && (
            <NewVersionCheckbox
              checked={newVersion}
              disabled={settingsLocked || startedToday}
              startedToday={startedToday}
              onChange={setNewVersion}
            />
          )}
        </fieldset>

        {!question && errorText && (
          <p role="alert" className="text-sm text-red-600 dark:text-red-400">
            {errorText}
          </p>
        )}

        <div className="flex flex-wrap gap-2 items-center justify-between pt-2">
          {canVersion && segType !== 'lap' && (
            <button
              type="button"
              onClick={handleReverse}
              disabled={isSaving || settingsLocked || !baseline.state}
              className="cursor-pointer rounded-lg border border-amber-300 dark:border-amber-800/60 bg-amber-50 dark:bg-amber-950/30 px-3 py-1.5 text-sm text-amber-700 dark:text-amber-400 hover:bg-amber-100 dark:hover:bg-amber-900/40 disabled:opacity-50 disabled:cursor-not-allowed"
            >
              ⇄ {t('segmentEdit.actions.reverseDirection')}
            </button>
          )}
          <div className="flex gap-2 ml-auto">
            <button type="button" onClick={onClose} disabled={isSaving} className={CANCEL_BUTTON}>
              {t('common.cancel')}
            </button>
            <button
              type="button"
              onClick={handleSave}
              disabled={!name.trim() || (visibility === 'shared' && !accessScopeId) || isSaving || conflictReloadError}
              className={PRIMARY_BUTTON}
            >
              {saveMut.isPending ? t('segmentEdit.actions.saving') : t('segmentEdit.actions.save')}
            </button>
          </div>
        </div>
      </SegmentEditShell>
      {question && questionDraft && (
        <SegmentChangeQuestion
          refusal={question.refusal}
          manualOnly={question.manualOnly}
          segmentType={initialSegType}
          draft={questionDraft}
          onDraftChange={next => {
            if (next.validFromDay !== questionDraft.validFromDay) setServerDateError(null)
            setQuestionDraft(next)
          }}
          serverDateError={serverDateError}
          saveError={segmentVersionStartError(saveMut.error) ? null : errorText}
          isPending={saveMut.isPending}
          onAnswer={answerQuestion}
          onBack={() => {
            saveMut.reset()
            setServerDateError(null)
            setQuestion(null)
          }}
        />
      )}
    </>
  )
}
