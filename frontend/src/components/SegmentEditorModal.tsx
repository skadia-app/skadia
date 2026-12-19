// frontend/src/components/SegmentEditorModal.tsx
import { createPortal } from 'react-dom'
import { useCallback, useEffect, useMemo, useRef, useState, useId } from 'react'
import { useTranslation } from 'react-i18next'
import 'maplibre-gl/dist/maplibre-gl.css'
import 'maplibre-gl-draw/dist/mapbox-gl-draw.css'
import { X } from 'lucide-react'
import { SegmentSidebar, type SegmentMetadata } from './segment-editor/SegmentSidebar'
import { TrackModeBottomBar, type TrackPoint } from './segment-editor/TrackModeBottomBar'
import { DrawModeBottomBar } from './segment-editor/DrawModeBottomBar'
import { LapModeBottomBar } from './segment-editor/LapModeBottomBar'
import { CheckpointModeBottomBar } from './segment-editor/CheckpointModeBottomBar'
import { CheckpointEditorPanel } from './segment-editor/CheckpointEditorPanel'
import { BIDIRECTIONAL_DEFAULT, deriveTrailDifficultyColor, type SegType } from './segment-editor/constants'
import GeoSearch from '@/components/map/GeoSearch'
import { cn } from '@/lib/utils'
import { SPORT_DEFS, sportLabel } from '@/lib/sportTaxonomy'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useSegmentPublication } from './segment-editor/useSegmentPublication'
import { useSegmentEnrichment } from './segment-editor/useSegmentEnrichment'
import { useSegmentEditorMap } from './segment-editor/useSegmentEditorMap'
import { useSegmentDrawing } from './segment-editor/useSegmentDrawing'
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
  onSuccess: (segmentId?: string) => void
  onClose: () => void
}

// Draw and checkpoint callers omit track points. Keep the effect dependency stable.
const EMPTY_TRACK_POINTS: TrackPoint[] = []

export default function SegmentEditorModal(props: SegmentEditorModalProps) {
  const { mode, trackPoints = EMPTY_TRACK_POINTS, sourceActivityId, onSuccess, onClose } = props
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)

  // ── All sport types for the sidebar selector ──────────────────────────────
  const allSportTypes = useMemo(
    () =>
      SPORT_DEFS.map(s => ({
        key: s.sportType,
        label: sportLabel(s.sportType, undefined, { language }),
        category: s.categoryKey,
      })),
    [language],
  )

  // ── Metadata state ────────────────────────────────────────────────────────
  const [meta, setMeta] = useState<SegmentMetadata>(() => ({
    name: '',
    segType: (mode === 'lap' ? 'lap' : 'standard') as SegType,
    sportTypes: null,
    sacScale: null,
    mtbScale: null,
    surface: null,
    difficultyColor: null,
    bidirectional: BIDIRECTIONAL_DEFAULT[(mode === 'lap' ? 'lap' : 'standard') as SegType],
    userEditedBidirectional: false,
    isPublic: !(mode === 'checkpoint' && !!sourceActivityId),
    visibility: mode === 'checkpoint' && !!sourceActivityId ? 'private' : 'public',
    accessScopeId: null,
  }))

  const patchMeta = useCallback((patch: Partial<SegmentMetadata>) => {
    setMeta(prev => {
      const next = { ...prev, ...patch }
      if (next.segType === 'trail') {
        next.difficultyColor = deriveTrailDifficultyColor(next.sacScale, next.mtbScale)
      }
      return next
    })
  }, [])

  // ── Initial-meta snapshot (for dirty-tracking of all meta fields) ─────────
  // Captured once when the component mounts (meta starts as all-empty defaults).
  // Any subsequent user change produces JSON inequality → isDirty fires.
  const initialMetaRef = useRef<SegmentMetadata | null>(null)
  useEffect(() => {
    if (initialMetaRef.current === null) {
      initialMetaRef.current = meta
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  const { drawRef, drawnCoords, setDrawnCoords, drawUndoLast, drawReverse, drawClear } = useSegmentDrawing()

  const track = useSegmentTrackState(trackPoints)
  const { editedTrackPoints, range, initialRange, handleRangeReset } = track

  // ── Discard-confirmation dialog ──────────────────────────────────────────
  const [discardDialogOpen, setDiscardDialogOpen] = useState(false)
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

  const editorMap = useSegmentEditorMap({ mode, trackPoints, drawRef, setDrawnCoords })
  const { mapContainerRef, mapRef, mapStyle, setMapStyle, supportedBase, heatmapOn, setHeatmapOn } = editorMap

  const { commitRangeToMap, handleTrackReverse } = useSegmentTrackMap(mode, editorMap, track)

  useSegmentCourseMap(mode, editorMap, trackPoints, course, t)

  // handleFullReset: resets both geometry selection and all form fields.
  // The initial meta shape mirrors the useState initializer at mount.
  const handleFullReset = useCallback(() => {
    handleRangeReset()
    clearCheckpoints()
    resetPublicationConsent()
    setMeta({
      name: '',
      segType: (mode === 'lap' ? 'lap' : 'standard') as SegType,
      sportTypes: null,
      sacScale: null,
      mtbScale: null,
      surface: null,
      difficultyColor: null,
      bidirectional: BIDIRECTIONAL_DEFAULT[(mode === 'lap' ? 'lap' : 'standard') as SegType],
      userEditedBidirectional: false,
      isPublic: !(mode === 'checkpoint' && !!sourceActivityId),
      visibility: mode === 'checkpoint' && !!sourceActivityId ? 'private' : 'public',
      accessScopeId: null,
    })
  }, [handleRangeReset, clearCheckpoints, resetPublicationConsent, mode, sourceActivityId])

  const info = useSegmentEditorInfo(mode, editedTrackPoints, range, drawnCoords)

  // ── Dirty state + close logic ─────────────────────────────────────────────
  // Checks all meta fields (name, sacScale, mtbScale, surface, difficultyColor,
  // sportTypes, segType, bidirectional, isPublic) via JSON deep-compare, plus
  // mode-specific coordinate/range changes.
  const isDirty = (() => {
    const initialMeta = initialMetaRef.current
    const metaChanged =
      initialMeta !== null ? JSON.stringify(meta) !== JSON.stringify(initialMeta) : meta.name.length > 0 // fallback before first effect fires (rare, same tick)
    return (
      metaChanged ||
      (mode === 'track' && (range[0] !== initialRange[0] || range[1] !== initialRange[1])) ||
      (mode === 'draw' && drawnCoords.length > 0) ||
      (mode === 'checkpoint' && checkpointControls.length > 0)
    )
  })()

  const handleClose = useCallback(() => {
    if (isDirty) {
      // Show the custom discard dialog instead of native window.confirm.
      setDiscardDialogOpen(true)
      return
    }
    onClose()
  }, [isDirty, onClose])

  useEffect(() => {
    const h = (e: KeyboardEvent) => {
      if (e.key === 'Escape') handleClose()
    }
    window.addEventListener('keydown', h)
    return () => window.removeEventListener('keydown', h)
  }, [handleClose])

  useEffect(() => {
    if (!isDirty) return
    const onBeforeUnload = (e: BeforeUnloadEvent) => {
      e.preventDefault()
      e.returnValue = ''
    }
    window.addEventListener('beforeunload', onBeforeUnload)
    return () => window.removeEventListener('beforeunload', onBeforeUnload)
  }, [isDirty])

  // ── Body-scroll-lock (B2) ────────────────────────────────────────────────
  useEffect(() => {
    const prev = document.body.style.overflow
    document.body.style.overflow = 'hidden'
    return () => {
      document.body.style.overflow = prev
    }
  }, [])

  // Focus-Trap
  const modalRootRef = useRef<HTMLDivElement | null>(null)
  useEffect(() => {
    const trap = (e: KeyboardEvent) => {
      if (e.key !== 'Tab') return
      const root = modalRootRef.current
      if (!root) return
      const focusable = root.querySelectorAll<HTMLElement>(
        'a[href], button:not([disabled]), textarea:not([disabled]), input:not([disabled]), select:not([disabled]), [tabindex]:not([tabindex="-1"])',
      )
      if (focusable.length === 0) return
      const first = focusable[0]
      const last = focusable[focusable.length - 1]
      const active = document.activeElement as HTMLElement | null
      if (e.shiftKey && active === first) {
        e.preventDefault()
        last.focus()
      } else if (!e.shiftKey && active === last) {
        e.preventDefault()
        first.focus()
      }
    }
    window.addEventListener('keydown', trap)
    return () => window.removeEventListener('keydown', trap)
  }, [])

  // ── Render ────────────────────────────────────────────────────────────────
  const content = (
    <div
      ref={modalRootRef}
      className="fixed inset-0 z-[200] flex flex-col bg-white dark:bg-neutral-950 text-neutral-900 dark:text-neutral-100"
    >
      {/* Top-Bar (B1-B4) */}
      <div className="flex items-center gap-2 border-b border-neutral-200 dark:border-neutral-800 bg-neutral-50 dark:bg-neutral-900 px-4 py-2.5 text-sm">
        <h2 className="font-semibold text-neutral-900 dark:text-neutral-100">{t(`segmentEditor.titles.${mode}`)}</h2>
        <div className="flex-1" />

        {/* B1 — Map-Style toggles: genuine segmented control */}
        <div className="flex items-center gap-0.5 rounded-lg bg-neutral-100 dark:bg-neutral-800 p-1">
          {supportedBase.map(l => (
            <button
              key={l.key}
              type="button"
              onClick={() => setMapStyle(l.key)}
              className={cn(
                'rounded-md px-2.5 py-1 text-xs font-medium transition-colors',
                mapStyle === l.key
                  ? 'bg-white dark:bg-neutral-700 shadow-sm text-neutral-900 dark:text-neutral-100'
                  : 'text-neutral-600 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-100',
              )}
            >
              {l.name}
            </button>
          ))}
        </div>

        {/* B3 — Heatmap toggle: visually separated from basemap group */}
        <div className="ml-3 border-l border-neutral-200 dark:border-neutral-700 pl-3">
          <button
            type="button"
            onClick={() => setHeatmapOn(v => !v)}
            aria-pressed={heatmapOn}
            className={cn(
              'rounded-md px-2.5 py-1 text-xs font-medium transition-colors',
              heatmapOn
                ? 'bg-accent-DEFAULT/10 text-accent-DEFAULT dark:text-accent-400 ring-1 ring-accent-DEFAULT/30'
                : 'text-neutral-600 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-100 hover:bg-neutral-100 dark:hover:bg-neutral-800',
            )}
          >
            {t('segmentEditor.map.heatmap')}
          </button>
        </div>

        {/* B2 — Close-X: plain icon-button, separated from toggles */}
        <button
          type="button"
          onClick={handleClose}
          aria-label={t('common.close')}
          className="ml-2 flex items-center justify-center rounded-md p-1.5 text-neutral-500 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800 hover:text-neutral-900 dark:hover:text-white transition-colors"
        >
          <X className="h-4 w-4" aria-hidden="true" />
        </button>
      </div>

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
        <div className="flex min-h-0 flex-1 flex-col">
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
            <DrawModeBottomBar
              pointCount={drawnCoords.length}
              onUndo={drawUndoLast}
              onClear={drawClear}
              onReverse={drawReverse}
              onReset={drawClear}
              onPreviewOrSave={handleSave}
            />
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

      {/* Custom discard-confirmation dialog */}
      {discardDialogOpen && (
        <div
          className="fixed inset-0 z-[300] flex items-center justify-center bg-black/50"
          aria-modal="true"
          role="dialog"
          aria-labelledby={discardDialogId}
          onClick={e => {
            if (e.target === e.currentTarget) setDiscardDialogOpen(false)
          }}
        >
          <div className="mx-4 w-full max-w-sm rounded-xl border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 p-6 shadow-2xl">
            <h3 id={discardDialogId} className="text-base font-semibold text-neutral-900 dark:text-neutral-100">
              {t('segmentEditor.discard.title')}
            </h3>
            <p className="mt-2 text-sm text-neutral-600 dark:text-neutral-400">{t('segmentEditor.discard.message')}</p>
            <div className="mt-5 flex justify-end gap-2">
              <button
                type="button"
                onClick={() => setDiscardDialogOpen(false)}
                className="rounded-md border border-neutral-200 dark:border-neutral-700 bg-neutral-100 dark:bg-neutral-800 px-3 py-1.5 text-sm text-neutral-700 dark:text-neutral-300 transition-colors hover:bg-neutral-200 dark:hover:bg-neutral-700"
              >
                {t('common.cancel')}
              </button>
              <button
                type="button"
                onClick={() => {
                  setDiscardDialogOpen(false)
                  onClose()
                }}
                className="rounded-md bg-accent-DEFAULT px-3 py-1.5 text-sm font-medium text-white transition-colors hover:bg-accent-600 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT focus-visible:ring-offset-1"
              >
                {t('segmentEditor.discard.confirm')}
              </button>
            </div>
          </div>
        </div>
      )}
      {privacyConfirmOpen && (
        <div
          className="fixed inset-0 z-[300] flex items-center justify-center bg-black/50"
          aria-modal="true"
          role="dialog"
          aria-labelledby={privacyConfirmDialogId}
          onClick={e => {
            if (e.target === e.currentTarget) cancelPublication()
          }}
        >
          <div className="mx-4 w-full max-w-sm rounded-xl border border-neutral-200 bg-white p-6 shadow-2xl dark:border-neutral-700 dark:bg-neutral-900">
            <h3 id={privacyConfirmDialogId} className="text-base font-semibold text-neutral-900 dark:text-neutral-100">
              {t('segmentEditor.privacy.title')}
            </h3>
            <p className="mt-2 text-sm text-neutral-600 dark:text-neutral-400">{t('segmentEditor.privacy.message')}</p>
            <div className="mt-5 flex justify-end gap-2">
              <button
                type="button"
                onClick={cancelPublication}
                className="rounded-md border border-neutral-200 bg-neutral-100 px-3 py-1.5 text-sm text-neutral-700 transition-colors hover:bg-neutral-200 dark:border-neutral-700 dark:bg-neutral-800 dark:text-neutral-300 dark:hover:bg-neutral-700"
              >
                {t('common.cancel')}
              </button>
              <button
                type="button"
                onClick={confirmPublication}
                className="rounded-md bg-accent-DEFAULT px-3 py-1.5 text-sm font-medium text-white transition-colors hover:bg-accent-600 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT focus-visible:ring-offset-1"
              >
                {t('segmentDetail.actions.publish')}
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  )

  return createPortal(content, document.body)
}
