// frontend/src/components/SegmentEditorModal.tsx
import { createPortal } from 'react-dom'
import { useCallback, useId, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import 'maplibre-gl/dist/maplibre-gl.css'
import type { Segment } from '@/api/segments'
import { SegmentSidebar } from './segment-editor/SegmentSidebar'
import { TrackModeBottomBar, type TrackPoint } from './segment-editor/TrackModeBottomBar'
import { DrawModeBottomBar } from './segment-editor/DrawModeBottomBar'
import { LapModeBottomBar } from './segment-editor/LapModeBottomBar'
import { CheckpointModeBottomBar } from './segment-editor/CheckpointModeBottomBar'
import { CheckpointEditorPanel } from './segment-editor/CheckpointEditorPanel'
import GeoSearch from '@/components/map/GeoSearch'
import { useUndoShortcuts } from '@/hooks/useUndoShortcuts'
import { useSegmentPublication } from './segment-editor/useSegmentPublication'
import { useSegmentEnrichment } from './segment-editor/useSegmentEnrichment'
import { useSegmentMetadata } from './segment-editor/useSegmentMetadata'
import { useSegmentDismissal } from './segment-editor/useSegmentDismissal'
import { SegmentEditorToolbar } from './segment-editor/SegmentEditorToolbar'
import { SegmentEditorConfirmationDialog } from './segment-editor/SegmentEditorConfirmationDialog'
import { useSegmentEditorMap } from './segment-editor/useSegmentEditorMap'
import { useSegmentDrawing } from './segment-editor/useSegmentDrawing'
import { useSegmentDrawingKeys, useSegmentDrawingMap } from './segment-editor/useSegmentDrawingMap'
import { useSegmentEditorInfo } from './segment-editor/useSegmentEditorInfo'
import { useSegmentTrackMap, useSegmentTrackState } from './segment-editor/trackEditing'
import { useSegmentCourseMap, useSegmentCourseState } from './segment-editor/courseEditing'

export {
  buildCheckpointControlPreviewData,
  checkpointControlCenter,
  createCheckpointControlAtCoordinate,
} from './segment-editor/checkpointGeometry'

export interface SegmentEditorModalProps {
  mode: 'track' | 'draw' | 'lap' | 'checkpoint'
  trackPoints?: TrackPoint[]
  sourceActivityId?: string
  onSuccess: (created: Segment) => void
  onClose: () => void
}

// Draw and checkpoint callers omit track points. Keep the effect dependency stable.
const EMPTY_TRACK_POINTS: TrackPoint[] = []

export default function SegmentEditorModal(props: SegmentEditorModalProps) {
  const { mode, trackPoints = EMPTY_TRACK_POINTS, sourceActivityId, onSuccess, onClose } = props
  const { t } = useTranslation()

  const { meta, patchMeta, resetMetadata, allSportTypes, metadataDirty } = useSegmentMetadata(mode)

  const drawing = useSegmentDrawing()
  const drawnCoords = drawing.smooth.coords

  const track = useSegmentTrackState(trackPoints)
  const { editedTrackPoints, range, initialRange, handleRangeReset } = track

  const discardDialogId = useId()
  const privacyConfirmDialogId = useId()

  const course = useSegmentCourseState()
  const { lapCrossings, detectedLaps, checkpointControls, clearLaps, clearCheckpoints } = course

  const enrichment = useSegmentEnrichment({ mode, track, drawnCoords, segType: meta.segType, patchMeta })

  const { handleSave, privacyConfirmOpen, cancelPublication, confirmPublication, resetPublicationConsent } =
    useSegmentPublication({
      mode,
      meta,
      sourceActivityId,
      onSuccess,
      geometry: { trackPoints, editedTrackPoints, range, drawnCoords, lapCrossings, checkpointControls },
    })

  const editorMap = useSegmentEditorMap({ mode, trackPoints })
  const { mapContainerRef, mapRef, selectedKey, setMapStyle, supportedBase, heatmapOn, setHeatmapOn } = editorMap

  const { commitRangeToMap, handleTrackReverse } = useSegmentTrackMap(mode, editorMap, track)

  const { cancelDrag, nudgeSelected } = useSegmentDrawingMap(mode === 'draw', editorMap, drawing)

  useSegmentCourseMap(mode, editorMap, trackPoints, course, t)

  // handleFullReset: resets both geometry selection and all form fields.
  // The initial meta shape mirrors the useState initializer at mount.
  const handleFullReset = useCallback(() => {
    handleRangeReset()
    clearCheckpoints()
    resetPublicationConsent()
    resetMetadata()
  }, [handleRangeReset, clearCheckpoints, resetPublicationConsent, resetMetadata])

  const info = useSegmentEditorInfo(mode, editedTrackPoints, range, drawnCoords)

  // ── Dirty state + close logic ─────────────────────────────────────────────
  // Checks all meta fields (name, sacScale, mtbScale, surface, difficultyColor,
  // sportTypes, segType, bidirectional, visibility) via JSON deep-compare, plus
  // mode-specific coordinate/range changes.
  const isDirty =
    metadataDirty ||
    (mode === 'track' && (range[0] !== initialRange[0] || range[1] !== initialRange[1])) ||
    (mode === 'draw' && drawing.changed) ||
    (mode === 'checkpoint' && checkpointControls.length > 0)

  const { modalRootRef, handleClose, discardDialogOpen, cancelDiscard, confirmDiscard } = useSegmentDismissal(
    isDirty,
    onClose,
    {
      cancelDialog: privacyConfirmOpen ? cancelPublication : null,
      stepBack: () => mode === 'draw' && (cancelDrag() || drawing.finishDrawing() || drawing.deselect()),
    },
  )
  const drawingKeysOn = mode === 'draw' && !discardDialogOpen && !privacyConfirmOpen
  const workAreaRef = useRef<HTMLDivElement | null>(null)
  useSegmentDrawingKeys(drawingKeysOn, drawing, nudgeSelected, workAreaRef)
  useUndoShortcuts({ undo: drawing.undo, redo: drawing.redo, enabled: drawingKeysOn })

  // ── Render ────────────────────────────────────────────────────────────────
  const content = (
    <div
      ref={modalRootRef}
      className="fixed inset-0 z-[200] flex flex-col bg-white dark:bg-neutral-950 text-neutral-900 dark:text-neutral-100"
    >
      <SegmentEditorToolbar
        mode={mode}
        supportedBase={supportedBase}
        mapStyle={selectedKey}
        onSelectStyle={setMapStyle}
        heatmapOn={heatmapOn}
        onToggleHeatmap={() => setHeatmapOn(value => !value)}
        onClose={handleClose}
      />

      {/* Middle — Sidebar (full-height) + right column (Map + BottomBar) */}
      <div className="flex min-h-0 flex-1">
        {/* Sidebar remains editable while selecting a segment. */}
        {/* min-h-0 is required so that div participates in flex shrinking and
            allows the child SegmentSidebar's overflow-y-auto to actually scroll. */}
        <div className="flex min-h-0 w-72 shrink-0 flex-col">
          <SegmentSidebar
            mode={mode}
            meta={meta}
            onMetaChange={patchMeta}
            info={info}
            allSportTypes={allSportTypes}
            onEnrichmentRequest={enrichment.request}
            enrichmentState={{ loading: enrichment.isPending }}
            enrichmentSources={enrichment.sources}
            onClearEnrichmentSource={enrichment.clearSource}
            enrichmentDisabledReason={enrichment.disabledReason}
            enrichmentStatus={enrichment.status}
          />
          {mode === 'checkpoint' && <CheckpointEditorPanel editor={course} />}
        </div>

        {/* Right column: Map (flex-1) + BottomBar (intrinsic height) */}
        <div ref={workAreaRef} className="flex min-h-0 flex-1 flex-col">
          {/* Map container — fills remaining vertical space */}
          <div className="relative min-h-0 flex-1">
            <div ref={mapContainerRef} className="h-full w-full" />
            <div className="absolute left-1/2 top-3 z-10 -translate-x-1/2">
              <GeoSearch mapRef={mapRef} embedded />
            </div>
            {/* Lap-mode instruction overlay */}
            {mode === 'lap' && lapCrossings.length === 0 && (
              <div
                role="status"
                aria-live="polite"
                className="pointer-events-none absolute bottom-4 left-1/2 -translate-x-1/2 rounded-md bg-black/70 px-4 py-2 text-sm text-neutral-200"
              >
                {t('segmentEditor.lap.clickTrackHint')}
              </div>
            )}
          </div>

          {/* BottomBar — docked below the map, only as wide as the right column */}
          {mode === 'track' && (
            <TrackModeBottomBar
              trackPoints={editedTrackPoints}
              range={range}
              onRangeChange={track.selectRange}
              onCommitRange={commitRangeToMap}
              onReverse={handleTrackReverse}
              onReset={handleRangeReset}
              onResetAll={handleFullReset}
              onPreviewOrSave={handleSave}
              onHover={track.setHoverIndex}
            />
          )}
          {mode === 'draw' && (
            <DrawModeBottomBar drawing={drawing} distanceKm={info?.distanceKm ?? 0} onSave={handleSave} />
          )}
          {mode === 'lap' && (
            <LapModeBottomBar detectedLaps={detectedLaps} onBack={clearLaps} onPreviewOrSave={handleSave} />
          )}
          {mode === 'checkpoint' && (
            <CheckpointModeBottomBar
              controlCount={checkpointControls.length}
              onClear={clearCheckpoints}
              onPreviewOrSave={handleSave}
            />
          )}
        </div>
      </div>

      {discardDialogOpen && (
        <SegmentEditorConfirmationDialog
          id={discardDialogId}
          title={t('segmentEditor.discard.title')}
          message={t('segmentEditor.discard.message')}
          confirmLabel={t('segmentEditor.discard.confirm')}
          onCancel={cancelDiscard}
          onConfirm={confirmDiscard}
        />
      )}
      {privacyConfirmOpen && (
        <SegmentEditorConfirmationDialog
          id={privacyConfirmDialogId}
          title={t('segmentEditor.privacy.title')}
          message={t('segmentEditor.privacy.message')}
          confirmLabel={t('segmentDetail.actions.publish')}
          onCancel={cancelPublication}
          onConfirm={confirmPublication}
        />
      )}
    </div>
  )

  return createPortal(content, document.body)
}
