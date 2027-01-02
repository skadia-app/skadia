import { useEffect, useState, type ReactNode, type RefObject } from 'react'
import { useTranslation } from 'react-i18next'
import { displayMapLayerName } from '@/lib/i18nDisplay'
import type { BaseStyle } from '@/lib/mapStyles'
import { type BaseMapChoice, baseMapChoices } from '@/lib/baseMapChoices'
import { MapLayerRow, MapLayerSections } from '@/components/MapLayerGroups'
import { MapLayerLabel } from '@/components/MapLayerLabel'
import { LayerPanel, type LayerPanelState } from '@/components/LayerPanel'
import { RowMenu } from '@/components/map/RowMenu'
import type { UseBaseMapStyleResult } from '@/hooks/useBaseMapStyle'

interface MapLayerPickerProps {
  catalog: UseBaseMapStyleResult
  setBaseStyle: (style: BaseStyle) => void
  /** The layers above the base map, none for a map without them. */
  panel?: LayerPanelState
  baseStylesCollapsed: boolean
  baseStylesFullRowRef: RefObject<HTMLDivElement | null>
  /** The row shown while the base styles are collapsed. */
  collapsedRowRef: RefObject<HTMLDivElement | null>
  /** Further choices at the end of the collapsed row. */
  children?: ReactNode
}

export function MapLayerPicker({
  catalog,
  setBaseStyle,
  panel,
  baseStylesCollapsed,
  baseStylesFullRowRef,
  collapsedRowRef,
  children,
}: MapLayerPickerProps) {
  const { t } = useTranslation()
  const { selectedKey, baseLayers, disabledLayers } = catalog
  const selectedBaseLayer = baseLayers.find(layer => layer.key === selectedKey)

  const [layerMenuOpen, setLayerMenuOpen] = useState(false)
  const [layerPanelOpen, setLayerPanelOpen] = useState(false)
  // Reset panel open state when layout switches between wide and collapsed variants
  useEffect(() => {
    setLayerPanelOpen(false)
    setLayerMenuOpen(false)
  }, [baseStylesCollapsed])

  // Escape belongs to the innermost open control before the surrounding map tool.
  useEffect(() => {
    if (layerMenuOpen || !layerPanelOpen) return
    const handleEscape = (event: KeyboardEvent) => {
      if (event.key !== 'Escape' || event.defaultPrevented || document.querySelector('[aria-modal="true"]')) return
      event.preventDefault()
      setLayerPanelOpen(false)
    }
    document.addEventListener('keydown', handleEscape)
    return () => document.removeEventListener('keydown', handleEscape)
  }, [layerMenuOpen, layerPanelOpen])

  const panelProps = panel && { ...panel, open: layerPanelOpen, onOpenChange: setLayerPanelOpen }

  const choices = baseMapChoices(baseLayers, disabledLayers)

  function renderOption(layer: BaseMapChoice, compact: boolean) {
    const size = compact ? 'w-full px-3 py-1.5 text-left' : 'flex-shrink-0 px-2.5 py-1'
    if (layer.missingCapability !== undefined) {
      return (
        <button
          key={layer.key}
          disabled
          title={t('map.requiresCapability', { capability: layer.missingCapability })}
          className={`${size} text-xs font-medium opacity-40 cursor-not-allowed text-neutral-600 dark:text-neutral-300`}
        >
          {displayMapLayerName(layer, t)}
        </button>
      )
    }
    return (
      <button
        key={layer.key}
        onClick={() => {
          setBaseStyle(layer.key)
          if (compact) setLayerMenuOpen(false)
        }}
        className={`flex items-center ${size} text-xs font-medium transition-colors cursor-pointer ${
          selectedKey === layer.key
            ? 'bg-accent-DEFAULT text-white'
            : 'text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-700'
        }`}
      >
        <MapLayerLabel layer={layer} />
      </button>
    )
  }
  return (
    <>
      {/* Base style selector: full row when wide, dropdown when narrow */}
      {/* z-20: the layer list opens over the controls in the middle. */}
      {/* max-w + overflow-x-auto: prevents clipping in the parent overflow-hidden map container */}
      <div
        ref={baseStylesFullRowRef}
        aria-hidden={baseStylesCollapsed || undefined}
        className={`absolute bottom-[var(--map-controls-bottom,1rem)] left-4 z-20 max-w-[calc(100%-2rem)] flex items-stretch shadow-md ${baseStylesCollapsed ? 'invisible pointer-events-none' : ''}`}
      >
        {/* Scrollable base-layer area — overflow-hidden kept here so LayerPanel can overflow upward */}
        <div
          className={`${panelProps ? 'rounded-l-lg' : 'rounded-lg'} overflow-hidden border border-neutral-300 dark:border-neutral-600 bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm flex-shrink min-w-0`}
        >
          <div className="flex overflow-x-auto [scrollbar-width:none] [&::-webkit-scrollbar]:hidden">
            <MapLayerRow layers={choices}>{layer => renderOption(layer, false)}</MapLayerRow>
          </div>
        </div>
        {/* LayerPanel — sibling outside overflow-hidden so its dropdown can overflow upward.
            No blur here: it would tie the dropdown to the button instead of the row. */}
        {panelProps && (
          <div className="border border-l-0 border-neutral-300 dark:border-neutral-600 bg-white/90 dark:bg-neutral-800/90 rounded-r-lg flex-shrink-0">
            <LayerPanel {...panelProps} />
          </div>
        )}
      </div>
      {baseStylesCollapsed && (
        <div className="absolute bottom-[var(--map-controls-bottom,1rem)] left-4 z-20 flex max-w-[calc(100%-2rem)] flex-wrap items-end gap-1">
          <div ref={collapsedRowRef} className="flex min-w-0 max-w-full flex-wrap items-end gap-1">
            <RowMenu
              open={layerMenuOpen}
              onOpenChange={setLayerMenuOpen}
              label={
                <span className="max-w-32 truncate">
                  {selectedBaseLayer ? <MapLayerLabel layer={selectedBaseLayer} /> : selectedKey}
                </span>
              }
            >
              <MapLayerSections layers={choices} headingClassName="px-3 pt-1.5 pb-0.5">
                {layer => renderOption(layer, true)}
              </MapLayerSections>
            </RowMenu>
            {panelProps && <LayerPanel buttonRounded {...panelProps} />}
          </div>
          {children}
        </div>
      )}
    </>
  )
}
