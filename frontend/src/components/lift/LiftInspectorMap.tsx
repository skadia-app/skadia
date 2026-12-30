import { useState } from 'react'
import 'maplibre-gl/dist/maplibre-gl.css'
import { HelpCircle, Flame } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { MapLayerButtons } from '@/components/MapLayerGroups'
import { useBaseMapStyle } from '@/hooks/useBaseMapStyle'
import { useHeatmapOverlay } from '@/hooks/useHeatmapTiles'
import { useCurrentUserId } from '@/providers/UserProvider'
import type { LiftCandidate, StreamPoint } from '@/api/types'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { localeForLanguage } from '@/i18n/languages'
import { CONFIDENCE_COLORS } from './liftInspectorPresentation'
import { useLiftInspectorMap } from './useLiftInspectorMap'
import { useLiftCandidateOverlays } from './useLiftCandidateOverlays'

export { CONFIDENCE_LABEL, CONFIDENCE_DESCRIPTIONS, getConfidenceKey } from './liftInspectorPresentation'
export { splitTrackAtGaps } from './useLiftInspectorMap'

interface LiftInspectorMapProps {
  candidates: LiftCandidate[]
  streams: StreamPoint[]
  highlightedCandidateId: string | null
  onCandidateClick: (id: string) => void
  onOpenHelp?: () => void
  /** Time zone of the activity, for the times in the popup. */
  timezone?: string | null
}

const LEGEND_ENTRIES = Object.entries(CONFIDENCE_COLORS)

export default function LiftInspectorMap({
  candidates,
  streams,
  highlightedCandidateId,
  onCandidateClick,
  onOpenHelp,
  timezone,
}: LiftInspectorMapProps) {
  const { t, i18n } = useTranslation()
  const userId = useCurrentUserId()
  const [pickedLayerKey, setPickedLayerKey] = useState<string | null>(null)
  const baseStyle = useBaseMapStyle({ selectedKey: pickedLayerKey })
  const { baseLayers: base, selectedKey: selectedBaseKey } = baseStyle
  const [showHeatmap, setShowHeatmap] = useState(false)
  const map = useLiftInspectorMap(streams, baseStyle)
  const { mapContainerRef, mapRef, mapReady, styleVersion, hasStream } = map
  useLiftCandidateOverlays(map, {
    candidates,
    streams,
    highlightedCandidateId,
    onCandidateClick,
    timezone,
    t,
    locale: localeForLanguage(supportedLanguageFrom(i18n.language)),
  })
  useHeatmapOverlay({
    mapRef,
    styleVersion,
    ready: mapReady,
    userId,
    enabled: showHeatmap && userId !== 'anon',
    before: 'inspector-track-line',
  })

  // The outer wrapper is the positioning context for legend / picker / heatmap
  // overlays (z-10+). min-h-[480px] is a safety net: if the flex-height
  // cascade collapses to 0 (modal layout edge cases, missing min-h-0 somewhere
  // up the tree), the wrapper still gives the map container a non-zero size.
  // The map container itself is a plain w-full h-full child — NOT absolute,
  // because MapLibre overrides `position: absolute` on its container with
  // `position: relative` during init, which would null out inset-0 stretching.
  return (
    <div className="relative w-full h-full min-h-[480px]" data-testid="lift-inspector-map-wrapper">
      <div
        ref={mapContainerRef}
        className="w-full h-full rounded-lg overflow-hidden bg-neutral-100 dark:bg-neutral-800"
        data-testid="lift-inspector-map"
      />

      {/* F11: empty-stream fallback overlay — shown above map without hiding the
          container (hiding would break the ResizeObserver and prevent map init). */}
      {!hasStream && (
        <div className="absolute inset-0 flex items-center justify-center pointer-events-none rounded-lg bg-neutral-100/70 dark:bg-neutral-900/70">
          <p className="text-sm text-neutral-500 dark:text-neutral-400 text-center px-4">
            {t('lift.inspector.noStreamMap')}
          </p>
        </div>
      )}

      {/* Toolbar bottom-left — layer picker as inline pill-buttons + heatmap toggle
          as a sibling card. NavigationControl owns top-right (MapLibre default),
          legend sits top-left, controls bottom-left. */}
      <div className="absolute bottom-3 left-3 z-10 max-w-[calc(100%-1.5rem)] flex items-center gap-1.5 flex-wrap pointer-events-auto">
        {base.length > 1 && (
          <MapLayerButtons layers={base} selectedKey={selectedBaseKey} onSelect={setPickedLayerKey} />
        )}
        <div className="flex items-center gap-1 bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm rounded-lg shadow-md px-2 py-1">
          <button
            onClick={() => setShowHeatmap(v => !v)}
            title={showHeatmap ? t('lift.inspector.hideHeatmap') : t('lift.inspector.showHeatmap')}
            data-testid="heatmap-toggle"
            className={[
              'flex items-center gap-1.5 text-xs font-medium rounded-md px-1.5 py-0.5 transition-colors cursor-pointer',
              showHeatmap
                ? 'text-accent-DEFAULT'
                : 'text-neutral-600 dark:text-neutral-300 hover:text-neutral-900 dark:hover:text-white',
            ].join(' ')}
          >
            <Flame className="w-3.5 h-3.5" aria-hidden="true" />
            {t('lift.inspector.heatmap')}
          </button>
        </div>
      </div>

      {/* Legend top-left — line-style → meaning mapping plus a help-icon that
          opens LiftHelpModal. */}
      <div
        className="absolute top-3 left-3 z-10 rounded-lg bg-white/90 dark:bg-neutral-900/90 border border-neutral-200 dark:border-neutral-700 shadow-md px-3 py-2 text-xs space-y-1 pointer-events-auto"
        aria-label={t('lift.inspector.legend.aria')}
      >
        <div className="flex items-center justify-between gap-2 mb-0.5">
          <span className="text-neutral-500 dark:text-neutral-400 font-medium text-[11px] uppercase tracking-wide">
            {t('lift.inspector.legend.title')}
          </span>
          {onOpenHelp && (
            <button
              onClick={onOpenHelp}
              aria-label={t('lift.inspector.legend.openHelp')}
              className="text-neutral-400 dark:text-neutral-500 hover:text-neutral-700 dark:hover:text-neutral-200 cursor-pointer transition-colors"
            >
              <HelpCircle className="w-4 h-4" aria-hidden="true" />
            </button>
          )}
        </div>
        {LEGEND_ENTRIES.map(([key, color]) => (
          <div key={key} className="flex items-center gap-1.5" title={t(`lift.review.confidence.${key}.description`)}>
            <span
              aria-hidden="true"
              style={{
                display: 'inline-block',
                width: 20,
                height: 4,
                borderRadius: 2,
                backgroundColor: color,
                ...(key === 'rejected'
                  ? {
                      backgroundImage: `repeating-linear-gradient(to right, ${color} 0, ${color} 4px, transparent 4px, transparent 7px)`,
                      backgroundColor: 'transparent',
                    }
                  : {}),
              }}
            />
            <span className="text-neutral-700 dark:text-neutral-300">{t(`lift.review.confidence.${key}.label`)}</span>
          </div>
        ))}
      </div>
    </div>
  )
}
