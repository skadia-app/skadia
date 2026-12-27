import { useEffect, useId, useMemo, useRef, useState, type ReactNode } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import type { TFunction } from 'i18next'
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
import { browserTimeZone, zonedDate } from '@/lib/taskSchedule'
import { cn } from '@/lib/utils'

// Shared Components
import { DifficultySelects } from './segment-editor/DifficultySelects'
import { SurfaceDropdown } from './segment-editor/SurfaceDropdown'
import { DifficultyColorPicker } from './segment-editor/DifficultyColorPicker'
import { ClimbTypePills } from './segment-editor/ClimbTypePills'
import { MapPreview } from './segment-editor/MapPreview'
import { SportCategoryChips } from './segment-editor/SportCategoryChips'
import {
  SegmentChangeQuestion,
  segmentChangeRefusal,
  type SegmentChangeRefusal,
} from './segment-editor/SegmentChangeQuestion'
import { SEGMENT_TYPES, selectableSegmentTypes, type ClimbType, type SegType } from './segment-editor/constants'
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

const CLIMB_TYPES: readonly ClimbType[] = ['standard', 'bergauf', 'bergab']

interface SaveRequest {
  payload: UpdateSegmentPayload
  publish: boolean
}

interface Props {
  segment: Segment
  onClose: () => void
  /** Starts at the question who may see the segment. */
  focusVisibility?: boolean
}

function isSegType(value: unknown): value is SegType {
  return typeof value === 'string' && SEGMENT_TYPES.includes(value as SegType)
}

function isClimbType(value: unknown): value is ClimbType {
  return typeof value === 'string' && CLIMB_TYPES.includes(value as ClimbType)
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

/** null when the server only asks something: that is no error for the user. */
function saveErrorText(error: Error, t: TFunction): string | null {
  if (isPublishPrivacyConfirmationError(error) || segmentChangeRefusal(error)) return null
  if (error instanceof ApiError) {
    if (error.json?.code === 'segment_settings_owner_only') return t('segmentEdit.settingsLocked')
    if (error.status === 403) return t('segmentEdit.errors.forbidden')
    if (error.status === 404) return t('segmentDetail.notFound')
  }
  const detail = refusalDetail(error)
  return detail ? t('segmentEdit.errors.saveWithDetail', { detail }) : t('segmentEdit.errors.save')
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
      onConflict={() => setRevision(n => n + 1)}
    />
  )
}

function SegmentEditForm({ segment, onClose, focusVisibility, onConflict }: Props & { onConflict: () => void }) {
  const visibilityRef = useRef<HTMLDivElement>(null)
  const qc = useQueryClient()
  const { t, i18n } = useTranslation()
  const language = isSupportedLanguage(i18n.language) ? i18n.language : FALLBACK_LANGUAGE
  const isCheckpointCourse = segment.course_kind === 'checkpoint_sequence'
  const allSportTypes = useMemo(
    () =>
      SPORT_DEFS.map(s => ({
        key: s.sportType,
        label: sportLabel(s.sportType, undefined, { language }),
        category: s.categoryKey,
      })),
    [language],
  )

  const [name, setName] = useState(segment.name)
  const [description, setDescription] = useState(segment.description ?? '')
  const initialDiffColor = (segment.segment_type_meta?.difficulty_color as 'blue' | 'red' | 'black' | null) ?? null
  const [diffColor, setDiffColor] = useState(initialDiffColor)
  const [sacScale, setSacScale] = useState((segment.segment_type_meta?.sac_scale as string | null) ?? null)
  const [mtbScale, setMtbScale] = useState((segment.segment_type_meta?.mtb_scale as string | null) ?? null)
  const [surface, setSurface] = useState((segment.segment_type_meta?.surface as string | null) ?? null)
  const [newVersion, setNewVersion] = useState(false)
  const [question, setQuestion] = useState<(SaveRequest & { refusal: SegmentChangeRefusal }) | null>(null)

  const rawInitialClimbType = segment.climb_type
  const initialClimbTypeSupported = isClimbType(rawInitialClimbType)
  const initialClimbType: ClimbType = initialClimbTypeSupported ? rawInitialClimbType : 'standard'
  const [climbType, setClimbType] = useState<ClimbType>(initialClimbType)
  const [climbTypeTouched, setClimbTypeTouched] = useState(false)

  const [visibility, setVisibility] = useState<SegmentVisibility>(segment.visibility)
  const [accessScopeId, setAccessScopeId] = useState<string | null>(segment.access_scope_id ?? null)
  const [bidirectional, setBidirectional] = useState<boolean>(segment.bidirectional ?? true)
  const rawInitialSegType = segment.segment_type
  const initialSegTypeSupported = isSegType(rawInitialSegType)
  const initialSegType: SegType = initialSegTypeSupported ? rawInitialSegType : 'standard'
  const [segType, setSegType] = useState<SegType>(initialSegType)
  const [segmentTypeTouched, setSegmentTypeTouched] = useState(false)
  const [storedSportTypes] = useState(
    () => segment.allowed_predicates?.map(p => (p.sub_type ? `${p.sport}:${p.sub_type}` : p.sport)) ?? null,
  )
  const sports = useSportSelectionByType(storedSportTypes, initialSegType, segType)

  /**
   * Leaves the direction alone: a correction would take efforts away. Details and sports that do not apply to the new
   * type are only hidden and not saved, so they are back when the user returns to the first type.
   */
  function handleSegTypeChange(newType: SegType) {
    setSegmentTypeTouched(true)
    setSegType(newType)
    setDiffColor(newType === initialSegType ? initialDiffColor : null)
  }

  const { openModal } = useModal()
  const { addToast, clearGroup } = useToast()
  const { askToPublish, canPublish } = usePublishSegment()
  const askAboutZone = useZoneConfirmation()
  const { data: capabilities } = useCapabilities()
  const segmentPublishAvailable = featureAvailable(capabilities, 'segment_publish')

  // Only the publish endpoint makes a segment public.
  const publishes = segmentPublishAvailable && segment.visibility !== 'public' && visibility === 'public'

  const { data: me } = useQuery({ queryKey: ['me'], queryFn: getMe, staleTime: 60_000 })
  // An admin may correct the details of someone else's segment, but not what decides about efforts.
  const settingsLocked = segment.created_by !== me?.user_id

  /** Contains only what the user changed: the server asks what a change of the settings means. */
  function buildPayload(): UpdateSegmentPayload {
    const payload: UpdateSegmentPayload = {
      ...changedFields(
        { name: segment.name, description: segment.description ?? '' },
        { name: name.trim(), description: description.trim() },
      ),
      ...(publishes ? {} : segmentAccessPatch(segment, visibility, accessScopeId)),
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
        initialAllowedPredicates: segment.allowed_predicates,
        touched: sports.touched,
      }),
      ...segmentMetaPatch(segType, initialSegType, segment.segment_type_meta, {
        sac_scale: sacScale,
        mtb_scale: mtbScale,
        surface,
        difficulty_color: diffColor,
      }),
      ...changedFields(
        {
          segment_type: rawInitialSegType,
          climb_type: rawInitialClimbType,
          bidirectional: segment.bidirectional ?? true,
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
    onClose()
    if (publish) askToPublish(segment)
  }

  const saveMut = useMutation({
    mutationFn: ({ payload }: SaveRequest) => updateSegment(segment.id, payload),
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
      const refusal = segmentChangeRefusal(error)
      if (refusal) {
        setQuestion({ refusal, payload, publish })
        return
      }
      askAboutZone(error, () => saveMut.mutate({ payload: { ...payload, privacy_zone_confirmed: true }, publish }))
    },
  })

  function withState(payload: UpdateSegmentPayload, stateOverride?: string): UpdateSegmentPayload {
    const needsState =
      payload.version_change !== undefined ||
      payload.climb_type !== undefined ||
      payload.terrain_type !== undefined ||
      payload.elevation_kind !== undefined ||
      payload.segment_type !== undefined ||
      payload.segment_type_meta !== undefined ||
      payload.allowed_predicates !== undefined ||
      payload.bidirectional !== undefined ||
      payload.visibility !== undefined ||
      payload.access_scope_id !== undefined
    const state = stateOverride ?? segment.state
    return needsState && state ? { ...payload, state } : payload
  }

  function handleSave() {
    const payload = buildPayload()
    if (newVersion) {
      const zone = browserTimeZone()
      payload.version_change = {
        kind: 'changed_since',
        valid_from_day: zonedDate(new Date(), zone),
        time_zone: zone,
        comparable: false,
      }
    }
    if (Object.keys(payload).length === 0) finish(publishes)
    else saveMut.mutate({ payload: withState(payload), publish: publishes })
  }

  function answerQuestion(change: SegmentVersionChange) {
    if (!question) return
    setQuestion(null)
    saveMut.mutate({
      payload: withState({ ...question.payload, version_change: change }, question.refusal.state),
      publish: question.publish,
    })
  }

  const conflictGroup = `segment-reverse-${segment.id}`
  const reverseMutation = useMutation({
    onMutate: () => clearGroup(conflictGroup),
    mutationFn: (state: string) => reverseSegment(segment.id, state),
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
      if (error instanceof ApiError && error.status === 409 && error.json?.code === 'segment_changed') {
        addToast({
          type: 'error',
          title: t('segmentEdit.toasts.changed'),
          message: t('segmentEdit.toasts.changedMessage'),
          group: conflictGroup,
          duration: 0,
        })
        invalidateSegmentResults(qc)
        onConflict()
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
  const isSaving = saveMut.isPending || reverseMutation.isPending
  function handleClose() {
    if (!isSaving) onClose()
  }

  function handleReverse() {
    const state = segment.state
    if (!state) return
    const swap = swappedClimbTypeOnReverse(segment)
    const effortMsg = swap
      ? t(
          segment.effort_count > 0
            ? 'segmentEdit.modals.reverseWithEffortsAndSwap'
            : 'segmentEdit.modals.reverseMessageAndSwap',
          {
            from: t(`segmentDetail.climbTypes.${swap.from}`),
            to: t(`segmentDetail.climbTypes.${swap.to}`),
          },
        )
      : segment.effort_count > 0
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
        {/* Map Preview */}
        <MapPreview
          geojsonTrack={segment.track_geojson || ''}
          height="160px"
          className="mb-2 rounded-lg overflow-hidden border border-neutral-200 dark:border-neutral-800"
        />

        <input
          value={name}
          onChange={e => setName(e.target.value)}
          placeholder={t('segmentEdit.fields.name')}
          className={AUTH_INPUT_CLASS}
        />

        <textarea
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
            <div className="flex flex-wrap gap-1.5" role="radiogroup" aria-label={t('segmentEdit.fields.segmentType')}>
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
          {!isCheckpointCourse && (segType === 'standard' || segType === 'trail') && (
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
            options={canPublish(segment) ? undefined : withdrawOptions(segment.visibility)}
            onChange={next => {
              setVisibility(next.visibility as SegmentVisibility)
              setAccessScopeId(next.access_scope_id ?? null)
            }}
          />
          {publishes && <p className="text-xs text-amber-400">{t('segmentEdit.publishHint')}</p>}
        </div>

        {!isCheckpointCourse && (
          <label className={cn('flex items-start gap-3', settingsLocked ? 'opacity-50' : 'cursor-pointer')}>
            <input
              type="checkbox"
              checked={newVersion}
              onChange={e => setNewVersion(e.target.checked)}
              disabled={settingsLocked}
              className="mt-0.5 rounded border-neutral-400 dark:border-neutral-600 accent-accent-DEFAULT"
            />
            <span className="text-sm text-neutral-700 dark:text-neutral-300">
              {t('segmentEdit.fields.newVersion')}
              <span className="block text-xs text-neutral-500 dark:text-neutral-400 mt-0.5">
                {t('segmentEdit.fields.newVersionHint')}
              </span>
            </span>
          </label>
        )}

        {errorText && <p className="text-sm text-red-600 dark:text-red-400">{errorText}</p>}

        <div className="flex gap-2 items-center justify-between pt-2">
          {!isCheckpointCourse && segType !== 'lap' && !isImportedLift(segment) && !segment.versions_read_only && (
            <button
              type="button"
              onClick={handleReverse}
              disabled={isSaving || settingsLocked || !segment.state}
              className="cursor-pointer rounded-lg border border-amber-300 dark:border-amber-800/60 bg-amber-50 dark:bg-amber-950/30 px-3 py-1.5 text-sm text-amber-700 dark:text-amber-400 hover:bg-amber-100 dark:hover:bg-amber-900/40 disabled:opacity-50 disabled:cursor-not-allowed"
            >
              ⇄ {t('segmentEdit.actions.reverseDirection')}
            </button>
          )}
          <div className="flex gap-2">
            <button onClick={onClose} disabled={isSaving} className={CANCEL_BUTTON}>
              {t('common.cancel')}
            </button>
            <button
              onClick={handleSave}
              disabled={!name.trim() || (visibility === 'shared' && !accessScopeId) || isSaving}
              className={PRIMARY_BUTTON}
            >
              {saveMut.isPending ? t('segmentEdit.actions.saving') : t('segmentEdit.actions.save')}
            </button>
          </div>
        </div>
      </SegmentEditShell>
      {question && (
        <SegmentChangeQuestion
          refusal={question.refusal}
          segmentType={initialSegType}
          onAnswer={answerQuestion}
          onBack={() => setQuestion(null)}
        />
      )}
    </>
  )
}
