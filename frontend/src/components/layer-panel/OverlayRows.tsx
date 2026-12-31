import { useEffect, useId, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { TriangleAlert } from 'lucide-react'
import type { MapLayer, UserMapLayer } from '@/api/mapLayers'
import OverlayLegend from '@/components/OverlayLegend'
import OverlayStatusNote from '@/components/OverlayStatusNote'
import ShippedOverlayNote from '@/components/ShippedOverlayNote'
import type { UserMapLayerDisplay } from '@/hooks/useUserMapLayers'
import { displayMapLayerName } from '@/lib/i18nDisplay'
import { layerNeedsHttpsAddress } from '@/lib/mapLayerAddress'
import { hasOverlayLegend } from '@/lib/overlayService'
import { shippedOverlayNote } from '@/lib/shippedOverlays'
import type { OverlayStatus } from '@/lib/vectorOverlay'
import { LayerNote } from './LayerNote'
import { LayerRow, OpacityRow } from './LayerRow'
import type { RowDragProps } from './useLayerDrag'

/** Below an overlay: what a shipped one shows, its legend, for maps whose service can be asked, and why it is not shown. */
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
  const note = shippedOverlayNote(layer)
  return (
    <>
      {(enabled || expanded) && note && (
        <LayerNote fixed>
          <ShippedOverlayNote text={note} />
        </LayerNote>
      )}
      {expanded && hasOverlayLegend(layer) && (
        <div className="pl-7 pr-2 pb-1">
          <OverlayLegend layer={layer} />
        </div>
      )}
      {enabled && <OverlayStatusNote status={status} details={expanded} />}
    </>
  )
}

export function UserLayerRow({
  drag,
  layer,
  status,
  onPatch,
  onLiveOpacity,
  tooFarOut,
}: {
  drag: RowDragProps
  layer: UserMapLayer
  status: OverlayStatus | undefined
  onPatch: (id: number, patch: UserMapLayerDisplay) => void
  onLiveOpacity: (id: number, opacity: number) => void
  tooFarOut: boolean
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
        tooFarOut={tooFarOut}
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

export function InstanceOverlayRow({
  layer,
  status,
  enabled,
  opacity,
  onToggle,
  onSetOpacity,
  tooFarOut,
}: {
  layer: MapLayer
  status: OverlayStatus | undefined
  enabled: boolean
  opacity: number
  onToggle: (key: string, enabled: boolean) => void
  onSetOpacity: (key: string, opacity: number) => void
  tooFarOut: boolean
}) {
  const { t } = useTranslation()
  const [expanded, setExpanded] = useState(false)
  const opacityId = useId()

  // Not part of layerEntries, so it cannot be dragged.
  return (
    <div>
      <LayerRow
        checked={enabled}
        onChange={v => onToggle(layer.key, v)}
        label={displayMapLayerName(layer, t)}
        opacity={opacity}
        expanded={expanded}
        onToggleOptions={() => setExpanded(e => !e)}
        tooFarOut={tooFarOut}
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
