// frontend/src/components/SegmentEditorModal.tsx
import { createPortal } from 'react-dom'
import { useCallback, useEffect, useMemo, useRef, useState, useId } from 'react'
import { useMutation } from '@tanstack/react-query'
import { useNavigate } from 'react-router-dom'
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
import { haversineM } from '@/lib/geoUtils'
import { useCapabilities } from '@/hooks/useCapabilities'
import { featureAvailable } from '@/lib/deploymentCapabilities'
import { createCheckpointCourse, createSegment, suggestSegmentEnrichment } from '@/api/segments'
import { useToast } from '@/lib/toast'
import { SPORT_DEFS, sportLabel } from '@/lib/sportTaxonomy'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { buildNewSegmentSportPatch } from './segment-editor/segmentSave'
import { useSegmentEditorMap, type SegmentDrawControl } from './segment-editor/useSegmentEditorMap'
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
  const navigate = useNavigate()
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const { addToast } = useToast()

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

  const { data: caps } = useCapabilities()
  const segmentEnrichmentSuggestUnavailable = !!caps && !featureAvailable(caps, 'segment_enrichment_suggest')
  // ── Draw-mode state ───────────────────────────────────────────────────────
  const drawRef = useRef<SegmentDrawControl | null>(null)
  const [drawnCoords, setDrawnCoords] = useState<Array<[number, number]>>([])

  const track = useSegmentTrackState(trackPoints)
  const { editedTrackPoints, range, initialRange, handleRangeReset } = track

  // ── Discard-confirmation dialog ──────────────────────────────────────────
  const [discardDialogOpen, setDiscardDialogOpen] = useState(false)
  const discardDialogId = useId()
  const [privacyConfirmOpen, setPrivacyConfirmOpen] = useState(false)
  const privacyConfirmDialogId = useId()
  const [sourceActivityPublishConfirmed, setSourceActivityPublishConfirmed] = useState(false)
  const sourceActivityPublishConfirmedRef = useRef(false)

  const course = useSegmentCourseState()
  const { lapCrossings, detectedLaps, checkpointControls, clearLaps, clearCheckpoints } = course

  // ── Enrichment state ─────────────────────────────────────────────────────
  const [enrichmentSources, setEnrichmentSources] = useState<
    Partial<Record<'surface' | 'sac' | 'mtb', { coverage: number } | null>>
  >({})

  // Reset enrichment badges on range change
  useEffect(() => {
    setEnrichmentSources({})
  }, [range])
  useEffect(() => {
    sourceActivityPublishConfirmedRef.current = sourceActivityPublishConfirmed
  }, [sourceActivityPublishConfirmed])
  useEffect(() => {
    sourceActivityPublishConfirmedRef.current = false
    setSourceActivityPublishConfirmed(false)
  }, [checkpointControls])

  // ── Enrichment mutation ───────────────────────────────────────────────────
  const enrichmentMutation = useMutation({
    mutationFn: suggestSegmentEnrichment,
    onSuccess: resp => {
      if (resp.reason === 'wintersport' || resp.reason === 'wassersport') return
      if (resp.reason === 'low_coverage') {
        addToast({ type: 'warning', title: t('segmentEditor.toasts.noOsmData') })
        return
      }
      const patch: Partial<SegmentMetadata> = {}
      const src: typeof enrichmentSources = {}
      if (resp.surface) {
        patch.surface = resp.surface.mixed ? 'Wechselnd' : (resp.surface.dominant ?? null)
        src.surface = { coverage: resp.coverage_pct }
      }
      if (resp.sac_scale) {
        patch.sacScale = resp.sac_scale.dominant ?? null
        src.sac = { coverage: resp.coverage_pct }
      }
      if (resp.mtb_scale) {
        patch.mtbScale = resp.mtb_scale.dominant ?? null
        src.mtb = { coverage: resp.coverage_pct }
      }
      patchMeta(patch)
      setEnrichmentSources(src)
    },
    onError: () => {
      addToast({ type: 'error', title: t('segmentEditor.toasts.osmFetchFailed'), message: t('common.retry') })
    },
  })

  const handleEnrichment = useCallback(() => {
    const coords: Array<[number, number]> =
      mode === 'track'
        ? editedTrackPoints.slice(range[0], range[1] + 1).map(p => [p.lng, p.lat])
        : mode === 'draw'
          ? drawnCoords
          : [] // lap-mode: enrichment disabled
    if (coords.length < 2) return
    enrichmentMutation.mutate({ coordinates: coords, seg_type: meta.segType })
  }, [mode, editedTrackPoints, range, drawnCoords, meta.segType, enrichmentMutation])

  const enrichmentDisabledReason = useMemo(() => {
    if (segmentEnrichmentSuggestUnavailable) return t('segmentEditor.enrichment.disabled.installation')
    if (meta.segType === 'wintersport') return t('segmentEditor.enrichment.disabled.winter')
    if (mode === 'track' && range[0] === range[1]) return t('segmentEditor.enrichment.disabled.noSelection')
    if (mode === 'draw' && drawnCoords.length < 2) return t('segmentEditor.enrichment.disabled.tooFewPoints')
    if (mode === 'lap') return t('segmentEditor.enrichment.disabled.lap')
    if (mode === 'checkpoint') return t('segmentEditor.enrichment.disabled.checkpoint')
    return undefined
  }, [segmentEnrichmentSuggestUnavailable, meta.segType, mode, range, drawnCoords.length, t])

  // ── Enrichment status text (screen-reader aria-live) ─────────────────────
  // Derived from enrichmentMutation state so SegmentSidebar's sr-only live
  // region announces both loading state AND the result (success / errors).
  const enrichmentStatus = useMemo(() => {
    if (enrichmentMutation.isPending) return t('segmentEditor.enrichment.status.loading')
    if (enrichmentMutation.isError) return t('segmentEditor.enrichment.status.error')
    const data = enrichmentMutation.data
    if (!data) return ''
    if (data.reason === 'low_coverage') return t('segmentEditor.enrichment.status.lowCoverage')
    if (data.reason === 'no_graph') return t('segmentEditor.enrichment.status.noGraph')
    if (data.reason === 'no_data') return t('segmentEditor.enrichment.status.noData')
    if (data.reason === 'wintersport') return '' // intentional no-op for winter
    const parts: string[] = []
    if (data.surface?.dominant) {
      const surfaceKey = `segmentsList.surfaces.${data.surface.dominant}`
      const surfaceValue = i18n.exists(surfaceKey) ? t(surfaceKey) : data.surface.dominant
      parts.push(t('segmentEditor.enrichment.status.surfacePart', { value: surfaceValue }))
    }
    if (data.sac_scale?.dominant) parts.push(`SAC ${data.sac_scale.dominant}`)
    if (data.mtb_scale?.dominant) parts.push(`MTB ${data.mtb_scale.dominant}`)
    const pct = Math.round((data.coverage_pct ?? 0) * 100)
    return parts.length > 0
      ? t('segmentEditor.enrichment.status.loadedWithDetails', { details: parts.join(', '), pct })
      : t('segmentEditor.enrichment.status.loaded', { pct })
  }, [enrichmentMutation.isPending, enrichmentMutation.isError, enrichmentMutation.data, t])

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

  const editorMap = useSegmentEditorMap({ mode, trackPoints, drawRef, setDrawnCoords })
  const { mapContainerRef, mapRef, mapStyle, setMapStyle, supportedBase, heatmapOn, setHeatmapOn } = editorMap

  const { commitRangeToMap, handleTrackReverse } = useSegmentTrackMap(mode, editorMap, track)

  useSegmentCourseMap(mode, editorMap, trackPoints, course, t)

  // handleFullReset: resets both geometry selection and all form fields.
  // The initial meta shape mirrors the useState initializer at mount.
  const handleFullReset = useCallback(() => {
    handleRangeReset()
    clearCheckpoints()
    sourceActivityPublishConfirmedRef.current = false
    setSourceActivityPublishConfirmed(false)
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
  }, [handleRangeReset, clearCheckpoints, mode, sourceActivityId])

  // ── Live-Info for sub-range ───────────────────────────────────────────────
  const info = useMemo(() => {
    if (mode === 'track') {
      const subset = editedTrackPoints.slice(range[0], range[1] + 1)
      let dist = 0,
        gain = 0,
        loss = 0
      for (let i = 1; i < subset.length; i++) {
        const a = subset[i - 1]
        const b = subset[i]
        dist += haversineM(a.lat, a.lng, b.lat, b.lng) / 1000
        if (a.elevation != null && b.elevation != null) {
          const dh = b.elevation - a.elevation
          if (dh > 0) gain += dh
          else loss += -dh
        }
      }
      return { distanceKm: dist, gainM: gain, lossM: loss }
    }
    if (mode === 'draw' && drawnCoords.length >= 2) {
      let dist = 0
      for (let i = 1; i < drawnCoords.length; i++) {
        const [lng1, lat1] = drawnCoords[i - 1]
        const [lng2, lat2] = drawnCoords[i]
        dist += haversineM(lat1, lng1, lat2, lng2) / 1000
      }
      return { distanceKm: dist, gainM: 0, lossM: 0 }
    }
    return null
  }, [mode, editedTrackPoints, range, drawnCoords])

  // ── Draw-mode actions ─────────────────────────────────────────────────────
  const drawUndoLast = useCallback(() => {
    const draw = drawRef.current
    if (!draw) return
    const all = draw.getAll()
    const feat = all.features.find((f: GeoJSON.Feature) => f.geometry.type === 'LineString')
    if (!feat || feat.geometry.type !== 'LineString') return
    const coords = feat.geometry.coordinates.slice(0, -1)
    if (coords.length < 2) {
      draw.deleteAll()
      setDrawnCoords([])
      return
    }
    feat.geometry.coordinates = coords
    draw.set({ type: 'FeatureCollection', features: [feat] })
    setDrawnCoords(coords as Array<[number, number]>)
  }, [])

  const drawReverse = useCallback(() => {
    setDrawnCoords(c => {
      const rev = [...c].reverse()
      const draw = drawRef.current
      if (draw) {
        draw.set({
          type: 'FeatureCollection',
          features: [
            {
              type: 'Feature',
              properties: {},
              geometry: { type: 'LineString', coordinates: rev },
            },
          ],
        })
      }
      return rev
    })
  }, [])

  const drawClear = useCallback(() => {
    drawRef.current?.deleteAll()
    setDrawnCoords([])
  }, [])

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
            onEnrichmentRequest={handleEnrichment}
            enrichmentState={{ loading: enrichmentMutation.isPending }}
            enrichmentSources={enrichmentSources}
            onClearEnrichmentSource={f => setEnrichmentSources(s => ({ ...s, [f]: null }))}
            enrichmentDisabledReason={enrichmentDisabledReason}
            enrichmentStatus={enrichmentStatus}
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
            if (e.target === e.currentTarget) setPrivacyConfirmOpen(false)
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
                onClick={() => setPrivacyConfirmOpen(false)}
                className="rounded-md border border-neutral-200 bg-neutral-100 px-3 py-1.5 text-sm text-neutral-700 transition-colors hover:bg-neutral-200 dark:border-neutral-700 dark:bg-neutral-800 dark:text-neutral-300 dark:hover:bg-neutral-700"
              >
                {t('common.cancel')}
              </button>
              <button
                type="button"
                onClick={() => {
                  sourceActivityPublishConfirmedRef.current = true
                  setSourceActivityPublishConfirmed(true)
                  setPrivacyConfirmOpen(false)
                  saveMutation.mutate()
                }}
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
