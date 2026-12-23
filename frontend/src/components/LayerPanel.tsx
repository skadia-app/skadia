import { useState, useId, useEffect, useRef, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { useNavigate, Link } from 'react-router-dom'
import type { MapOverlayState } from '@/lib/mapFilterState'
import type { CoverageOverlayState, CoverageCompositeState } from '@/hooks/useCoverageOverlays'
import type { MapLayer, UserMapLayer } from '@/api/mapLayers'
import type { LayerEntry } from '@/hooks/useLayerOrder'
import { useSystemLayerVisibility } from '@/hooks/useSystemLayerVisibility'
import type { UserMapLayerDisplay } from '@/hooks/useUserMapLayers'
import OverlayLegend from '@/components/OverlayLegend'
import OverlayStatusNote from '@/components/OverlayStatusNote'
import { COVERAGE_GROUPS, coverageVisibilityKey, type CoverageGroup } from '@/lib/coverageLayers'
import { layerNeedsHttpsAddress } from '@/lib/mapLayerAddress'
import { MapLayerSections } from '@/components/MapLayerGroups'
import { mapLayerId } from '@/lib/mapLayerSource'
import { hasOverlayService } from '@/lib/overlayService'
import { userLayerEntryKey, userMapLayerId } from '@/lib/userMapLayer'
import type { OverlayStatus } from '@/lib/vectorOverlay'
import { TriangleAlert } from 'lucide-react'
import { LayerCheckbox, LayerRow, OpacityRow } from './layer-panel/LayerRow'
import {
  buildRowDrag,
  useLayerDrag,
  zoneEndKey,
  type LayerDragApi,
  type RowDragProps,
} from './layer-panel/useLayerDrag'

/** What the panel shows and changes, without whether it is open. */
export interface LayerPanelState {
  overlayState: MapOverlayState
  onOverlayChange: (key: keyof MapOverlayState, value: boolean) => void
  coverageState: CoverageOverlayState
  onCoverageUpdate: (key: keyof CoverageOverlayState, update: Partial<CoverageCompositeState>) => void
  onCoverageToggleLayer: (composite: keyof CoverageOverlayState, layer: string, enabled: boolean) => void
  systemOverlays: MapLayer[]
  systemOverlayEnabled: Record<string, boolean>
  systemOverlayOpacity: Record<string, number>
  onToggleSystemOverlay: (key: string, enabled: boolean) => void
  onSetSystemOverlayOpacity: (key: string, opacity: number) => void
  /** Of the overlays with an external vector style, by the id of the overlay on the map. */
  overlayStatus: Record<string, OverlayStatus>
  userOverlays: UserMapLayer[]
  onPatchUserLayer: (id: number, patch: UserMapLayerDisplay) => void
  /** Live-preview hook: writes opacity into the local query cache
   * (driving the map's setPaintProperty via paint-update) without sending a
   * network PATCH. The slider uses this on every drag step and only calls
   * onPatchUserLayer on pointer-up — otherwise a fast drag spams the backend
   * and trips its rate limiter (HTTP 429), whose onError rollback then snaps
   * the controlled slider back to the pre-mutation value mid-drag. */
  onLiveOpacityPreview: (id: number, opacity: number) => void
  layerEntries: LayerEntry[]
  onMoveTo: (key: string, toKey: string | null, fallbackZone?: 'above' | 'below') => void
}

export interface LayerPanelProps extends LayerPanelState {
  open: boolean
  onOpenChange: (open: boolean) => void
  buttonRounded?: boolean
}

// ---------- Specialized rows ----------

function SummitsRow({
  drag,
  overlayState,
  onOverlayChange,
  label,
}: {
  drag: RowDragProps
  overlayState: MapOverlayState
  onOverlayChange: (key: keyof MapOverlayState, value: boolean) => void
  label: string
}) {
  const [expanded, setExpanded] = useState(false)
  const navigate = useNavigate()
  const { t } = useTranslation()

  return (
    <div>
      <LayerRow
        drag={drag}
        checked={overlayState.showSummits}
        onChange={v => onOverlayChange('showSummits', v)}
        label={label}
        expanded={expanded}
        onToggleOptions={() => setExpanded(e => !e)}
      />
      {expanded && (
        <div className="ml-9 mr-2 mb-1 border-l border-neutral-200 dark:border-neutral-700 pl-3 py-1 space-y-1">
          {overlayState.showSummits && (
            <label className="flex items-center gap-2 text-[11px] cursor-pointer text-neutral-600 dark:text-neutral-300">
              <LayerCheckbox
                checked={overlayState.summitsOnlyVisited}
                onChange={v => onOverlayChange('summitsOnlyVisited', v)}
              />
              <span>{t('map.layers.summits.onlyVisited')}</span>
            </label>
          )}
          <button
            onClick={() => navigate('/map/summits')}
            className="text-[11px] text-neutral-600 dark:text-neutral-300 hover:text-accent-DEFAULT hover:underline cursor-pointer"
          >
            {t('map.layers.summits.openCollection')}
          </button>
        </div>
      )}
    </div>
  )
}

function CoverageRow({
  drag,
  group,
  state,
  onUpdate,
  onToggleLayer,
}: {
  drag: RowDragProps
  group: CoverageGroup
  state: CoverageCompositeState
  onUpdate: (key: keyof CoverageOverlayState, update: Partial<CoverageCompositeState>) => void
  onToggleLayer: (composite: keyof CoverageOverlayState, layer: string, enabled: boolean) => void
}) {
  const { t } = useTranslation()
  const [expanded, setExpanded] = useState(false)
  const toggles = group.sublayers.flatMap(({ toggle }) => toggle ?? [])
  const enabledSublayerCount = toggles.filter(({ key }) => state.layers[key] ?? true).length
  const sublabelId = useId()

  return (
    <div>
      <LayerRow
        drag={drag}
        dot={group.dot}
        checked={state.enabled}
        onChange={v => onUpdate(group.key, { enabled: v })}
        label={
          <>
            {t(group.labelKey)}
            {toggles.length > 0 && (
              <span className="ml-1.5 text-neutral-400 dark:text-neutral-500 tabular-nums">
                ({enabledSublayerCount}/{toggles.length})
              </span>
            )}
          </>
        }
        opacity={state.opacity}
        expanded={expanded}
        onToggleOptions={() => setExpanded(e => !e)}
      />
      {expanded && (
        <div className="mb-1">
          <OpacityRow
            value={state.opacity}
            onChange={v => onUpdate(group.key, { opacity: v })}
            labelId={sublabelId}
            disabled={!state.enabled}
          />
          {toggles.length > 0 && (
            <div className="ml-9 mr-2 border-l border-neutral-200 dark:border-neutral-700 pl-3 py-1 space-y-1">
              {toggles.map(({ key, labelKey }) => (
                <label
                  key={key}
                  className="flex items-center gap-2 text-[11px] cursor-pointer text-neutral-600 dark:text-neutral-300"
                >
                  <LayerCheckbox
                    checked={state.layers[key] ?? true}
                    onChange={v => onToggleLayer(group.key, key, v)}
                    disabled={!state.enabled}
                  />
                  <span>{t(labelKey)}</span>
                </label>
              ))}
            </div>
          )}
        </div>
      )}
    </div>
  )
}

/** Below an overlay: its legend, for maps whose service can be asked, and why it is not shown. */
function OverlayNotes({
  layer,
  status,
  enabled,
  expanded,
}: {
  layer: MapLayer | UserMapLayer
  status: OverlayStatus | undefined
  enabled: boolean
  expanded: boolean
}) {
  return (
    <>
      {expanded && hasOverlayService(layer) && (
        <div className="pl-7 pr-2 pb-1">
          <OverlayLegend layer={layer} />
        </div>
      )}
      {enabled && <OverlayStatusNote status={status} details={expanded} />}
    </>
  )
}

function UserLayerRow({
  drag,
  layer,
  status,
  onPatch,
  onLiveOpacity,
}: {
  drag: RowDragProps
  layer: UserMapLayer
  status: OverlayStatus | undefined
  onPatch: (id: number, patch: UserMapLayerDisplay) => void
  onLiveOpacity: (id: number, opacity: number) => void
}) {
  const { t } = useTranslation()
  const [expanded, setExpanded] = useState(false)
  const opacityId = useId()
  const externalOpacity = layer.default_opacity ?? 100
  // Local slider state: decouples the controlled <input value=…> from the
  // external query cache during a drag. The external cache flips back to the
  // pre-PATCH value whenever the backend rate-limits a mid-burst PATCH (HTTP
  // 429 → onError rollback to ctx.prev), which would otherwise snap the
  // slider thumb back to the old number while the user is still dragging.
  const [opacityLocal, setOpacityLocal] = useState(externalOpacity)
  const draggingRef = useRef(false)
  const lastCommittedRef = useRef(externalOpacity)

  // Pull external updates only when the user isn't actively dragging — e.g.
  // a refetch after the commit-PATCH, or another tab updating the layer.
  useEffect(() => {
    if (!draggingRef.current) {
      setOpacityLocal(externalOpacity)
      lastCommittedRef.current = externalOpacity
    }
  }, [externalOpacity])

  const handleLive = (v: number) => {
    draggingRef.current = true
    setOpacityLocal(v)
    // Cheap optimistic-cache write so MapLibre's paint-update op runs and the
    // map opacity follows the slider in real time. No network PATCH yet.
    onLiveOpacity(layer.id, v)
  }

  const handleCommit = (v: number) => {
    draggingRef.current = false
    // Compare against the last committed value, not the live-preview prop:
    // the optimistic preview can already have moved externalOpacity to `v`.
    if (v !== lastCommittedRef.current) {
      lastCommittedRef.current = v
      onPatch(layer.id, { default_opacity: v })
    }
  }

  return (
    <div>
      <LayerRow
        drag={drag}
        checked={layer.enabled}
        onChange={v => onPatch(layer.id, { enabled: v })}
        label={layer.name}
        mark={
          layerNeedsHttpsAddress(layer) && (
            <span
              className="flex-shrink-0 text-amber-600 dark:text-amber-400"
              title={t('components.userCustomLayers.badges.httpsRequiredTitle')}
            >
              <TriangleAlert className="w-3 h-3" aria-hidden="true" />
              <span className="sr-only">
                {t('components.userCustomLayers.badges.httpsRequired')}:{' '}
                {t('components.userCustomLayers.badges.httpsRequiredTitle')}
              </span>
            </span>
          )
        }
        opacity={opacityLocal}
        expanded={expanded}
        onToggleOptions={() => setExpanded(e => !e)}
      />
      {expanded && (
        <OpacityRow
          value={opacityLocal}
          onChange={handleLive}
          onCommit={handleCommit}
          labelId={opacityId}
          disabled={!layer.enabled}
        />
      )}
      <OverlayNotes layer={layer} status={status} enabled={layer.enabled} expanded={expanded} />
    </div>
  )
}

function InstanceOverlayRow({
  layer,
  status,
  enabled,
  opacity,
  onToggle,
  onSetOpacity,
}: {
  layer: MapLayer
  status: OverlayStatus | undefined
  enabled: boolean
  opacity: number
  onToggle: (key: string, enabled: boolean) => void
  onSetOpacity: (key: string, opacity: number) => void
}) {
  const [expanded, setExpanded] = useState(false)
  const opacityId = useId()

  // Not part of layerEntries, so it cannot be dragged.
  return (
    <div>
      <LayerRow
        checked={enabled}
        onChange={v => onToggle(layer.key, v)}
        label={layer.name}
        opacity={opacity}
        expanded={expanded}
        onToggleOptions={() => setExpanded(e => !e)}
      />
      {expanded && (
        <OpacityRow
          value={opacity}
          onChange={v => onSetOpacity(layer.key, v)}
          labelId={opacityId}
          disabled={!enabled}
        />
      )}
      <OverlayNotes layer={layer} status={status} enabled={enabled} expanded={expanded} />
    </div>
  )
}

// ---------- Section header ----------

function ZoneHeader({ icon, label }: { icon: 'above' | 'below'; label: string }) {
  return (
    <div className="flex items-center gap-1.5 px-2 pt-1 pb-0.5">
      <svg
        className="w-3 h-3 text-neutral-400 dark:text-neutral-500"
        viewBox="0 0 12 12"
        fill="currentColor"
        aria-hidden="true"
      >
        {icon === 'above' ? <path d="M6 2L1.5 7h3v3h3V7h3z" /> : <path d="M6 10L1.5 5h3V2h3v3h3z" />}
      </svg>
      <span className="text-[10px] font-semibold text-neutral-500 dark:text-neutral-400 uppercase tracking-wider">
        {label}
      </span>
    </div>
  )
}

// ---------- Zones ----------

const SYSTEM_ABOVE_KEYS = ['summits', 'waters', 'forests', 'visitedPois', 'amenities'] as const
type SystemAboveKey = (typeof SYSTEM_ABOVE_KEYS)[number]

const SYSTEM_ABOVE_META: Record<SystemAboveKey, { fallbackKey: string; visKey: string; flag: keyof MapOverlayState }> =
  {
    summits: { fallbackKey: 'map.layers.system.summits', visKey: 'summits', flag: 'showSummits' },
    waters: { fallbackKey: 'map.layers.system.waters', visKey: 'waters', flag: 'showWaters' },
    forests: { fallbackKey: 'map.layers.system.forests', visKey: 'forests', flag: 'showForests' },
    visitedPois: { fallbackKey: 'map.layers.system.visitedPois', visKey: 'visited_pois', flag: 'showVisitedPois' },
    amenities: { fallbackKey: 'map.layers.system.amenities', visKey: 'amenities_tiles', flag: 'showAmenities' },
  }

// Shared row renderer used by both zones — the entry's zone is layout-only.
// Any layer type (system vector, coverage raster, user raster) must render in
// whatever zone it currently sits in, otherwise cross-zone drag silently drops it.
function renderLayerRow(
  entry: LayerEntry,
  drag: RowDragProps,
  panel: LayerPanelState,
  visibility: (key: string) => { enabled: boolean; label: string | null },
  t: (key: string) => string,
): ReactNode {
  if ((SYSTEM_ABOVE_KEYS as readonly string[]).includes(entry.key)) {
    const meta = SYSTEM_ABOVE_META[entry.key as SystemAboveKey]
    const vis = visibility(meta.visKey)
    if (!vis.enabled) return null
    if (entry.key === 'summits') {
      return (
        <SummitsRow
          key={entry.key}
          drag={drag}
          overlayState={panel.overlayState}
          onOverlayChange={panel.onOverlayChange}
          label={vis.label ?? t(meta.fallbackKey)}
        />
      )
    }
    return (
      <LayerRow
        key={entry.key}
        drag={drag}
        checked={Boolean(panel.overlayState[meta.flag])}
        onChange={v => panel.onOverlayChange(meta.flag, v)}
        label={vis.label ?? t(meta.fallbackKey)}
      />
    )
  }

  const coverageGroup = COVERAGE_GROUPS.find(group => group.entryKey === entry.key)
  if (coverageGroup) {
    if (!coverageGroup.sublayers.some(sublayer => visibility(coverageVisibilityKey(sublayer)).enabled)) return null
    return (
      <CoverageRow
        key={entry.key}
        drag={drag}
        group={coverageGroup}
        state={panel.coverageState[coverageGroup.key]}
        onUpdate={panel.onCoverageUpdate}
        onToggleLayer={panel.onCoverageToggleLayer}
      />
    )
  }

  const userOverlay = panel.userOverlays.find(layer => userLayerEntryKey(layer) === entry.key)
  if (userOverlay) {
    return (
      <UserLayerRow
        key={entry.key}
        drag={drag}
        layer={userOverlay}
        status={panel.overlayStatus[userMapLayerId(userOverlay)]}
        onPatch={panel.onPatchUserLayer}
        onLiveOpacity={panel.onLiveOpacityPreview}
      />
    )
  }

  return null
}

/** The layers above or below the activities. `children` follow the ones the user can arrange. */
function LayerZone({
  zone,
  label,
  className = '',
  panel,
  dnd,
  children,
}: {
  zone: LayerEntry['zone']
  label: string
  className?: string
  panel: LayerPanelState
  dnd: LayerDragApi
  children?: ReactNode
}) {
  const { visibility } = useSystemLayerVisibility()
  const { t } = useTranslation()
  const entries = panel.layerEntries.filter(e => e.zone === zone)

  return (
    <div className={`space-y-0.5 ${className}`}>
      <ZoneHeader icon={zone} label={label} />
      {entries.map(entry => renderLayerRow(entry, buildRowDrag(entry.key, dnd), panel, visibility, t))}
      <div
        onDragOver={e => dnd.onDragOverZone(e, zone)}
        onDrop={e => dnd.onDropZone(e, zone)}
        className={`relative h-2 mx-1 rounded transition-colors ${
          dnd.state.draggingKey && dnd.state.overKey === zoneEndKey(zone)
            ? 'bg-accent-DEFAULT/20 before:absolute before:inset-x-0 before:top-0 before:h-px before:bg-accent-DEFAULT'
            : ''
        }`}
        aria-hidden="true"
      />
      {children}
    </div>
  )
}

function InstanceOverlays({ panel }: { panel: LayerPanelState }) {
  if (panel.systemOverlays.length === 0) return null
  return (
    <>
      <div className="mt-1 mb-0.5 mx-2 border-t border-neutral-200 dark:border-neutral-700" />
      <MapLayerSections layers={panel.systemOverlays} headingClassName="px-2 pt-1 pb-0.5">
        {layer => (
          <InstanceOverlayRow
            key={layer.key}
            layer={layer}
            status={panel.overlayStatus[mapLayerId(layer)]}
            enabled={panel.systemOverlayEnabled[layer.key] ?? false}
            opacity={panel.systemOverlayOpacity[layer.key] ?? layer.default_opacity}
            onToggle={panel.onToggleSystemOverlay}
            onSetOpacity={panel.onSetSystemOverlayOpacity}
          />
        )}
      </MapLayerSections>
    </>
  )
}

// ---------- Panel ----------

export function LayerPanel(props: LayerPanelProps) {
  const { t } = useTranslation()
  const { open, onOpenChange: setOpen } = props
  const titleId = useId()
  const dnd = useLayerDrag(props.onMoveTo)
  const buttonRounded = props.buttonRounded ?? false

  const anyActive =
    Object.values(props.overlayState).some(Boolean) ||
    Object.values(props.coverageState).some(group => group.enabled) ||
    props.userOverlays.some(l => l.enabled) ||
    props.systemOverlays.some(l => props.systemOverlayEnabled[l.key])

  return (
    // The panel stays within the row of the caller, however short it is.
    <div className="flex flex-col gap-1">
      {open && (
        <div
          id={`layer-panel-${titleId}`}
          role="region"
          aria-labelledby={titleId}
          className="absolute bottom-full mb-1 left-[max(0px,calc(100%-18rem))] w-[min(18rem,calc(100vw-2rem))] rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white/95 dark:bg-neutral-800/95 backdrop-blur-sm shadow-xl overflow-hidden"
        >
          <div className="flex items-center justify-between px-3 py-2 border-b border-neutral-200 dark:border-neutral-700">
            <span
              id={titleId}
              className="text-xs font-semibold text-neutral-600 dark:text-neutral-300 uppercase tracking-wide"
            >
              {t('map.layers.title')}
            </span>
            <button
              onClick={() => setOpen(false)}
              aria-label={t('map.layers.close')}
              className="p-1 rounded text-neutral-400 hover:text-neutral-700 hover:bg-neutral-200/70 dark:hover:text-neutral-200 dark:hover:bg-neutral-700/60 cursor-pointer transition-colors"
            >
              <svg className="w-3.5 h-3.5" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2">
                <line x1="18" y1="6" x2="6" y2="18" />
                <line x1="6" y1="6" x2="18" y2="18" />
              </svg>
            </button>
          </div>
          <div className="px-2 py-2 space-y-2 max-h-[min(70vh,calc(100dvh-11.5rem-var(--map-controls-bottom,1rem)))] overflow-y-auto">
            <LayerZone zone="above" label={t('map.layers.aboveActivities')} panel={props} dnd={dnd} />
            <LayerZone
              zone="below"
              label={t('map.layers.belowActivities')}
              className="bg-neutral-50/60 dark:bg-neutral-900/30 rounded -mx-1 px-1 pt-1 pb-1"
              panel={props}
              dnd={dnd}
            >
              <InstanceOverlays panel={props} />
            </LayerZone>
          </div>
          <div className="px-3 py-2 border-t border-neutral-200 dark:border-neutral-700">
            <Link
              to="/settings?tab=karte"
              className="text-[11px] text-neutral-500 dark:text-neutral-400 hover:text-neutral-800 dark:hover:text-neutral-200 transition-colors"
            >
              {t('map.layers.manageLayers')}
            </Link>
          </div>
        </div>
      )}
      <button
        onClick={() => setOpen(!open)}
        aria-label={open ? t('map.layers.close') : t('map.layers.open')}
        aria-expanded={open}
        title={t('map.layers.title')}
        className={`flex items-center gap-1.5 px-2.5 py-1 text-xs font-medium transition-colors cursor-pointer flex-shrink-0 backdrop-blur-sm ${
          buttonRounded ? 'rounded-lg border border-neutral-300 dark:border-neutral-600 shadow-md' : 'rounded-r-lg'
        } ${
          open || anyActive
            ? 'bg-accent-DEFAULT text-white border-transparent'
            : 'bg-white/90 dark:bg-neutral-800/90 text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-700'
        }`}
      >
        <svg
          className="w-3.5 h-3.5"
          viewBox="0 0 24 24"
          fill="none"
          stroke="currentColor"
          strokeWidth="2"
          strokeLinecap="round"
          strokeLinejoin="round"
          aria-hidden="true"
        >
          <polygon points="12 2 2 7 12 12 22 7 12 2" />
          <polyline points="2 17 12 22 22 17" />
          <polyline points="2 12 12 17 22 12" />
        </svg>
        {t('map.layers.title')}
      </button>
    </div>
  )
}
