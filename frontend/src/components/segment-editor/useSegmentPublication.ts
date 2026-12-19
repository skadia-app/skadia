import { useCallback, useEffect, useRef, useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { useNavigate } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { createCheckpointCourse, createSegment, type CheckpointControl } from '@/api/segments'
import { useToast } from '@/lib/toast'
import type { SegmentEditorModalProps } from '../SegmentEditorModal'
import type { SegmentMetadata } from './SegmentSidebar'
import type { TrackPoint } from './TrackModeBottomBar'
import { buildNewSegmentSportPatch } from './segmentSave'

interface EditorGeometry {
  trackPoints: TrackPoint[]
  editedTrackPoints: TrackPoint[]
  range: [number, number]
  drawnCoords: [number, number][]
  lapCrossings: number[]
  checkpointControls: CheckpointControl[]
}

interface PublishSegmentOptions {
  mode: SegmentEditorModalProps['mode']
  meta: SegmentMetadata
  sourceActivityId: string | undefined
  onSuccess: SegmentEditorModalProps['onSuccess']
  geometry: EditorGeometry
}

export function useSegmentPublication({ mode, meta, sourceActivityId, onSuccess, geometry }: PublishSegmentOptions) {
  const { trackPoints, editedTrackPoints, range, drawnCoords, lapCrossings, checkpointControls } = geometry
  const navigate = useNavigate()
  const { t } = useTranslation()
  const { addToast } = useToast()
  const [privacyConfirmOpen, setPrivacyConfirmOpen] = useState(false)
  const [sourceActivityPublishConfirmed, setSourceActivityPublishConfirmed] = useState(false)
  const sourceActivityPublishConfirmedRef = useRef(false)

  const resetPublicationConsent = useCallback(() => {
    sourceActivityPublishConfirmedRef.current = false
    setSourceActivityPublishConfirmed(false)
  }, [])

  useEffect(() => {
    sourceActivityPublishConfirmedRef.current = sourceActivityPublishConfirmed
  }, [sourceActivityPublishConfirmed])
  useEffect(() => {
    resetPublicationConsent()
  }, [checkpointControls, resetPublicationConsent])

  // ── Save mutation ─────────────────────────────────────────────────────────
  const saveMutation = useMutation({
    mutationFn: async () => {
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
          source_activity_publish_confirmed: sourceActivityPublishConfirmedRef.current,
        })
      }
      // Build coordinates array (note: editedTrackPoints includes reverse)
      const coords =
        mode === 'track'
          ? editedTrackPoints.slice(range[0], range[1] + 1).map(p => [p.lng, p.lat])
          : mode === 'draw'
            ? drawnCoords
            : // Lap-mode: only the single lap between the first two crossings.
              // lapCrossings[0..1] are point-indices into trackPoints; save is
              // disabled (LapModeBottomBar) when lapCrossings.length < 2.
              mode === 'lap' && lapCrossings.length >= 2
              ? trackPoints.slice(lapCrossings[0], lapCrossings[1] + 1).map(p => [p.lng, p.lat])
              : trackPoints.map(p => [p.lng, p.lat]) // fallback: full track (should not reach)

      const geojson_track = JSON.stringify({
        type: 'LineString',
        coordinates: coords,
      })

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
        source_activity_publish_confirmed: sourceActivityPublishConfirmedRef.current,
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
      onSuccess(created.id)
    },
    onError: err => {
      addToast({ type: 'error', title: t('segmentEditor.toasts.saveFailed'), message: String(err) })
    },
  })

  // ── Save with frontend validation ────────────────────────────────────────
  // Provides immediate user feedback for missing required fields instead of
  // silently dispatching a request that the backend would reject with 4xx.
  const handleSave = useCallback(() => {
    if (!meta.name.trim()) {
      addToast({
        type: 'warning',
        title: t('segmentEditor.validation.nameRequiredTitle'),
        message: t('segmentEditor.validation.nameRequiredMessage'),
      })
      return
    }
    if (mode === 'track') {
      const count = range[1] - range[0] + 1
      if (count < 2) {
        addToast({
          type: 'warning',
          title: t('segmentEditor.validation.selectionTooShortTitle'),
          message: t('segmentEditor.validation.selectionTooShortMessage'),
        })
        return
      }
    }
    if (mode === 'draw' && drawnCoords.length < 2) {
      addToast({
        type: 'warning',
        title: t('segmentEditor.validation.segmentTooShortTitle'),
        message: t('segmentEditor.validation.segmentTooShortMessage'),
      })
      return
    }
    if (mode === 'checkpoint' && checkpointControls.length < 2) {
      addToast({
        type: 'warning',
        title: t('segmentEditor.validation.checkpointsRequiredTitle'),
        message: t('segmentEditor.validation.checkpointsRequiredMessage'),
      })
      return
    }
    if (meta.visibility === 'shared' && !meta.accessScopeId) {
      addToast({
        type: 'warning',
        title: t('segmentEditor.validation.scopeRequiredTitle'),
        message: t('segmentEditor.validation.scopeRequiredMessage'),
      })
      return
    }
    if (sourceActivityId && meta.visibility !== 'private' && !sourceActivityPublishConfirmed) {
      setPrivacyConfirmOpen(true)
      return
    }
    saveMutation.mutate()
  }, [
    meta.name,
    meta.visibility,
    meta.accessScopeId,
    mode,
    range,
    drawnCoords.length,
    checkpointControls.length,
    sourceActivityId,
    sourceActivityPublishConfirmed,
    saveMutation,
    addToast,
    t,
  ])

  const cancelPublication = useCallback(() => setPrivacyConfirmOpen(false), [])
  const confirmPublication = useCallback(() => {
    sourceActivityPublishConfirmedRef.current = true
    setSourceActivityPublishConfirmed(true)
    setPrivacyConfirmOpen(false)
    saveMutation.mutate()
  }, [saveMutation])

  return { handleSave, privacyConfirmOpen, cancelPublication, confirmPublication, resetPublicationConsent }
}
