// frontend/src/components/SegmentEditorModal.tsx
import { createPortal } from 'react-dom'
import { useCallback, useId, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import 'maplibre-gl/dist/maplibre-gl.css'
import type { Segment } from '@/api/segments'
import { SegmentDetailsSheet } from './segment-editor/SegmentDetailsSheet'
import { SegmentSidebar } from './segment-editor/SegmentSidebar'
import { TrackModeBottomBar, type TrackPoint } from './segment-editor/TrackModeBottomBar'
import { DrawModeBottomBar } from './segment-editor/DrawModeBottomBar'
import { LapModeBottomBar } from './segment-editor/LapModeBottomBar'
import { CheckpointModeBottomBar } from './segment-editor/CheckpointModeBottomBar'
import { CheckpointEditorPanel } from './segment-editor/CheckpointEditorPanel'
import GeoSearch from '@/components/map/GeoSearch'
import { useUndoShortcuts } from '@/hooks/useUndoShortcuts'
import { cn } from '@/lib/utils'
import { useSegmentPublication } from './segment-editor/useSegmentPublication'
import { useSegmentEnrichment } from './segment-editor/useSegmentEnrichment'
import { useSegmentMetadata } from './segment-editor/useSegmentMetadata'
import { useSegmentDismissal } from './segment-editor/useSegmentDismissal'
import { useDetailsSheet } from './segment-editor/useDetailsSheet'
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

/**
 * For fingers every control is at least 44 pixels wide and high, also those of
 * components used elsewhere. Smaller text in a field would make some browsers
 * zoom in when it gets the focus.
 */
const TOUCH_SIZES = [
  'pointer-coarse:[&_:is(button,select,input:not([type=checkbox]))]:min-h-11 pointer-coarse:[&_button]:min-w-11',
  'pointer-coarse:[&_label:has([type=checkbox])]:min-h-11 pointer-coarse:[&_:is(select,input)]:text-base',
].join(' ')

// Draw and checkpoint callers omit track points. Keep the effect dependency stable.
const EMPTY_TRACK_POINTS: TrackPoint[] = []

export default function SegmentEditorModal(props: SegmentEditorModalProps) {
  const { mode, trackPoints = EMPTY_TRACK_POINTS, sourceActivityId, onSuccess, onClose } = props
  const { t } = useTranslation()

  const { meta, patchMeta, resetMetadata, allSportTypes, metadataDirty } = useSegmentMetadata(mode)

  const drawing = useSegmentDrawing()
  const drawnCoords = drawing.smooth.coords

  const track = useSegmentTrackState(trackPoints)
  const { editedTrackPoints, range, handleRangeReset, handleTrackReset } = track

  const discardDialogId = useId()
  const privacyConfirmDialogId = useId()

  const course = useSegmentCourseState()
  const { lapCrossings, detectedLaps, checkpointControls, clearLaps, clearCheckpoints } = course

  const enrichment = useSegmentEnrichment({ mode, track, drawnCoords, segType: meta.segType, patchMeta })

  const { sheetOpen, openDetails, closeDetails, toggleDetails, detailsRef, detailsButtonRef } = useDetailsSheet()

  const {
    handleSave,
    saving,
    privacyConfirmOpen,
    cancelPublication,
    confirmPublication,
    resetPublication,
    missingField,
  } = useSegmentPublication({
    mode,
    meta,
    sourceActivityId,
    onSuccess,
    onMissingField: () => openDetails('[aria-invalid="true"]'),
    geometry: { trackPoints, editedTrackPoints, range, drawnCoords, lapCrossings, checkpointControls },
  })

  const editorMap = useSegmentEditorMap({ mode, trackPoints: editedTrackPoints })
  const { mapContainerRef, mapRef, selectedKey, setMapStyle, supportedBase, heatmapOn, setHeatmapOn } = editorMap

  const { commitRangeToMap } = useSegmentTrackMap(mode, editorMap, track)

  const { stepBack, nudgeSelected } = useSegmentDrawingMap(mode === 'draw', editorMap, drawing)

  useSegmentCourseMap(mode, editorMap, trackPoints, course, t)

  // handleFullReset: resets both geometry selection and all form fields.
  // The initial meta shape mirrors the useState initializer at mount.
  const handleFullReset = useCallback(() => {
    handleTrackReset()
    clearCheckpoints()
    resetPublication()
    resetMetadata()
  }, [handleTrackReset, clearCheckpoints, resetPublication, resetMetadata])

  const info = useSegmentEditorInfo(mode, editedTrackPoints, range, drawnCoords)

  // ── Dirty state + close logic ─────────────────────────────────────────────
  // Checks all meta fields (name, sacScale, mtbScale, surface, difficultyColor,
  // sportTypes, segType, bidirectional, visibility) via JSON deep-compare, plus
  // mode-specific coordinate/range changes.
  const isDirty =
    metadataDirty ||
    (mode === 'track' && track.changed) ||
    (mode === 'draw' && drawing.changed) ||
    (mode === 'checkpoint' && checkpointControls.length > 0)

  const { modalRootRef, handleClose, discardDialogOpen, cancelDiscard, confirmDiscard } = useSegmentDismissal(
    isDirty,
    onClose,
    {
      cancelDialog: privacyConfirmOpen ? cancelPublication : null,
      closeSheet: sheetOpen ? closeDetails : null,
      stepBack,
    },
  )
  const drawingKeysOn = mode === 'draw' && !discardDialogOpen && !privacyConfirmOpen && !sheetOpen
  const workAreaRef = useRef<HTMLDivElement | null>(null)
  useSegmentDrawingKeys(drawingKeysOn, drawing, nudgeSelected, workAreaRef)
  useUndoShortcuts({ undo: drawing.undo, redo: drawing.redo, enabled: drawingKeysOn })

  const barActions = {
    onSave: handleSave,
    saving,
    details: {
      name: meta.name.trim(),
      open: sheetOpen,
      onToggle: toggleDetails,
      buttonRef: detailsButtonRef,
    },
  }

  // ── Render ────────────────────────────────────────────────────────────────
  const content = (
    <div
      ref={modalRootRef}
      className={cn(
        'fixed inset-0 z-[200] flex flex-col bg-white dark:bg-neutral-950 text-neutral-900 dark:text-neutral-100',
        TOUCH_SIZES,
      )}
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

      {/* The details beside map and bar. On a phone they lie above the map, and the bar stays visible:
          below the map, or beside it when the phone lies on its side. */}
      <div
        className={cn(
          'grid min-h-0 flex-1 grid-cols-[18rem_minmax(0,1fr)] grid-rows-[minmax(0,1fr)_auto]',
          // The bar scrolls rather than leave no map.
          'compact:grid-cols-[minmax(0,1fr)] compact:grid-rows-[minmax(min(12rem,45%),1fr)_minmax(0,auto)] low:grid-cols-[minmax(0,1fr)_19rem] low:grid-rows-[minmax(0,1fr)]',
        )}
      >
        <SegmentDetailsSheet open={sheetOpen} onClose={closeDetails} sheetRef={detailsRef}>
          <SegmentSidebar
            mode={mode}
            meta={meta}
            missingField={missingField}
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
        </SegmentDetailsSheet>

        {/* Not a box of its own: map and bar are cells of the grid. */}
        <div ref={workAreaRef} className="contents">
          <div className="relative min-h-0 compact:col-start-1 compact:row-start-1" inert={sheetOpen}>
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
              onReverse={track.handleTrackReverse}
              onReset={handleRangeReset}
              onResetAll={handleFullReset}
              {...barActions}
              onHover={track.setHoverIndex}
            />
          )}
          {mode === 'draw' && (
            <DrawModeBottomBar drawing={drawing} distanceKm={info?.distanceKm ?? 0} {...barActions} />
          )}
          {mode === 'lap' && <LapModeBottomBar detectedLaps={detectedLaps} onBack={clearLaps} {...barActions} />}
          {mode === 'checkpoint' && (
            <CheckpointModeBottomBar
              controlCount={checkpointControls.length}
              onClear={clearCheckpoints}
              {...barActions}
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
          title={t('segmentDetail.modals.privacyTitle')}
          message={t('segmentDetail.modals.privacyMessage')}
          confirmLabel={t('segmentDetail.modals.showAnyway')}
          onCancel={cancelPublication}
          onConfirm={confirmPublication}
        />
      )}
    </div>
  )

  return createPortal(content, document.body)
}
