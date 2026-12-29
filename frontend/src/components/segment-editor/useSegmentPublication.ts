import { useCallback, useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { useNavigate } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { ApiError } from '@/api/client'
import { segmentCourseReason, validateSegmentCourse } from '@/lib/segmentCourse'
import { createCheckpointCourse, createSegment, type CheckpointControl } from '@/api/segments'
import { isPublishPrivacyConfirmationError } from '@/lib/segmentPrivacyConfirmation'
import { useToast } from '@/lib/toast'
import type { SegmentEditorModalProps } from '../SegmentEditorModal'
import type { SegmentMetadata } from './SegmentSidebar'
import type { TrackPoint } from './TrackModeBottomBar'
import { buildNewSegmentSportPatch } from './segmentSave'

interface EditorGeometry {
  editedTrackPoints: TrackPoint[]
  range: [number, number]
  drawnCoords: [number, number][]
  /** The line of the lap course, or null without laps. */
  lapTrack: string | null
  checkpointControls: CheckpointControl[]
}

interface PublishSegmentOptions {
  mode: SegmentEditorModalProps['mode']
  meta: SegmentMetadata
  sourceActivityId: string | undefined
  onSuccess: SegmentEditorModalProps['onSuccess']
  /** Saving stopped at a field that is now marked as missing. */
  onMissingField: () => void
  geometry: EditorGeometry
}

/** A field without which a segment cannot be saved. */
export type RequiredField = 'name' | 'scope'

function firstMissingField(meta: SegmentMetadata): RequiredField | null {
  if (!meta.name.trim()) return 'name'
  return meta.visibility === 'shared' && !meta.accessScopeId ? 'scope' : null
}

function geometryWarning(
  mode: PublishSegmentOptions['mode'],
  coursePoints: () => [number, number][],
  controls: number,
  t: ReturnType<typeof useTranslation>['t'],
) {
  if (mode === 'checkpoint' && controls < 2)
    return {
      title: t('segmentEditor.validation.checkpointsRequiredTitle'),
      message: t('segmentEditor.validation.checkpointsRequiredMessage'),
    }
  if (mode !== 'track' && mode !== 'draw') return
  const points = coursePoints()
  if (points.length < 2) {
    const key = mode === 'track' ? 'selectionTooShort' : 'segmentTooShort'
    return { title: t(`segmentEditor.validation.${key}Title`), message: t(`segmentEditor.validation.${key}Message`) }
  }
  const reason = validateSegmentCourse(points)
  if (reason) return { title: t('segmentEditor.toasts.saveFailed'), message: t(`segmentEditor.validation.${reason}`) }
}

export function useSegmentPublication({
  mode,
  meta,
  sourceActivityId,
  onSuccess,
  onMissingField,
  geometry,
}: PublishSegmentOptions) {
  const { editedTrackPoints, range, drawnCoords, lapTrack, checkpointControls } = geometry
  const coursePoints = useCallback((): [number, number][] => {
    return mode === 'track' ? editedTrackPoints.slice(range[0], range[1] + 1).map(p => [p.lng, p.lat]) : drawnCoords
  }, [mode, editedTrackPoints, range, drawnCoords])
  const navigate = useNavigate()
  const { t } = useTranslation()
  const { addToast } = useToast()
  const [privacyConfirmOpen, setPrivacyConfirmOpen] = useState(false)

  // Fields are marked only after an attempt to save.
  const [saveAttempted, setSaveAttempted] = useState(false)
  const missingField = saveAttempted ? firstMissingField(meta) : null

  const resetPublication = useCallback(() => setSaveAttempted(false), [])

  // ── Save mutation ─────────────────────────────────────────────────────────
  const saveMutation = useMutation({
    // Without a connection it fails with a message instead of waiting silently.
    networkMode: 'always',
    mutationFn: async (zoneConfirmed: boolean) => {
      if (mode === 'checkpoint') {
        const { userEditedBidirectional, ...savePayload } = meta
        void userEditedBidirectional
        if (savePayload.visibility === 'shared' && !savePayload.accessScopeId) {
          throw new Error('shared checkpoint courses require a sharing scope')
        }
        const sportPatch = buildNewSegmentSportPatch('standard', savePayload.sportTypes)
        return createCheckpointCourse({
          name: savePayload.name,
          sport_group: sportPatch.sport_group,
          allowed_predicates: sportPatch.allowed_predicates,
          visibility: savePayload.visibility,
          access_scope_id: savePayload.visibility === 'shared' ? (savePayload.accessScopeId ?? null) : undefined,
          controls: checkpointControls,
          source_activity_id: sourceActivityId,
          privacy_zone_confirmed: zoneConfirmed || undefined,
        })
      }
      // The preview of the laps already made the line of a lap course.
      const geojson_track =
        mode === 'lap'
          ? lapTrack
          : JSON.stringify({
              type: 'LineString',
              coordinates: coursePoints(),
            })
      if (geojson_track === null) throw new Error('a lap course requires laps')

      // Strip pure-UI flag before send
      const { userEditedBidirectional, ...savePayload } = meta
      void userEditedBidirectional
      if (savePayload.visibility === 'shared' && !savePayload.accessScopeId) {
        throw new Error('shared segments require a sharing scope')
      }
      const sportPatch = buildNewSegmentSportPatch(savePayload.segType, savePayload.sportTypes)

      return createSegment({
        name: savePayload.name,
        sport_group: sportPatch.sport_group,
        segment_type: savePayload.segType,
        allowed_predicates: sportPatch.allowed_predicates,
        bidirectional: savePayload.bidirectional,
        segment_type_meta: {
          surface: savePayload.surface,
          sac_scale: savePayload.sacScale,
          mtb_scale: savePayload.mtbScale,
          difficulty_color: savePayload.difficultyColor,
        },
        visibility: savePayload.visibility,
        access_scope_id: savePayload.visibility === 'shared' ? (savePayload.accessScopeId ?? null) : undefined,
        climb_type: savePayload.climbType ?? 'standard',
        geojson_track,
        source_activity_id: sourceActivityId,
        privacy_zone_confirmed: zoneConfirmed || undefined,
      })
    },
    onSuccess: created => {
      addToast({
        type: 'success',
        title: t('segmentEditor.toasts.saved'),
        message: created.name,
        duration: 8000,
        action: {
          label: t('segmentEditor.toasts.view'),
          onClick: () => navigate(`/segments/${created.id}`),
        },
      })
      onSuccess(created)
    },
    onError: err => {
      if (isPublishPrivacyConfirmationError(err)) {
        setPrivacyConfirmOpen(true)
        return
      }
      const reason =
        err instanceof ApiError && err.json?.code === 'segment_course_invalid' && segmentCourseReason(err.json.reason)
      addToast({
        type: 'error',
        title: t('segmentEditor.toasts.saveFailed'),
        message: reason ? t(`segmentEditor.validation.${reason}`) : String(err),
        duration: 0,
      })
    },
  })

  // ── Save with frontend validation ────────────────────────────────────────
  // Provides immediate user feedback for missing required fields instead of
  // silently dispatching a request that the backend would reject with 4xx.
  const handleSave = useCallback(() => {
    // The button stays enabled, because a disabled one would lose the focus.
    if (saveMutation.isPending) return
    if (firstMissingField(meta)) {
      setSaveAttempted(true)
      onMissingField()
      return
    }
    const warning = geometryWarning(mode, coursePoints, checkpointControls.length, t)
    if (warning) {
      addToast({ type: 'warning', ...warning })
      return
    }
    saveMutation.mutate(false)
  }, [meta, onMissingField, mode, coursePoints, checkpointControls.length, saveMutation, addToast, t])

  const cancelPublication = useCallback(() => setPrivacyConfirmOpen(false), [])
  const confirmPublication = useCallback(() => {
    setPrivacyConfirmOpen(false)
    saveMutation.mutate(true)
  }, [saveMutation])

  return {
    saving: saveMutation.isPending,
    handleSave,
    privacyConfirmOpen,
    cancelPublication,
    confirmPublication,
    resetPublication,
    missingField,
  }
}
