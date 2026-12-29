import { useEffect, useState, type RefObject } from 'react'
import { useTranslation } from 'react-i18next'
import { displayMapLayerName } from '@/lib/i18nDisplay'
import type { BaseStyle } from '@/lib/mapStyles'
import { type BaseMapChoice, baseMapChoices } from '@/lib/baseMapChoices'
import { MapLayerRow, MapLayerSections } from '@/components/MapLayerGroups'
import { MapLayerLabel } from '@/components/MapLayerLabel'
import { LayerPanel, type LayerPanelState } from '@/components/LayerPanel'
import type { UseBaseMapStyleResult } from '@/hooks/useBaseMapStyle'

interface MapLayerPickerProps {
  catalog: UseBaseMapStyleResult
  setBaseStyle: (style: BaseStyle) => void
  panel: LayerPanelState
  baseStylesCollapsed: boolean
  baseStylesFullRowRef: RefObject<HTMLDivElement | null>
  /** The row shown while the base styles are collapsed. */
  collapsedRowRef: RefObject<HTMLDivElement | null>
}

export function MapLayerPicker({
  catalog,
  setBaseStyle,
  panel,
  baseStylesCollapsed,
  baseStylesFullRowRef,
  collapsedRowRef,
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
    if (!layerMenuOpen && !layerPanelOpen) return
    const handleEscape = (event: KeyboardEvent) => {
      if (event.key !== 'Escape' || event.defaultPrevented || document.querySelector('[aria-modal="true"]')) return
      event.preventDefault()
      if (layerMenuOpen) setLayerMenuOpen(false)
      else setLayerPanelOpen(false)
    }
    document.addEventListener('keydown', handleEscape)
    return () => document.removeEventListener('keydown', handleEscape)
  }, [layerMenuOpen, layerPanelOpen])

  const panelProps = { ...panel, open: layerPanelOpen, onOpenChange: setLayerPanelOpen }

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
        <div className="rounded-l-lg overflow-hidden border border-neutral-300 dark:border-neutral-600 bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm flex-shrink min-w-0">
          <div className="flex overflow-x-auto [scrollbar-width:none] [&::-webkit-scrollbar]:hidden">
            <MapLayerRow layers={choices}>{layer => renderOption(layer, false)}</MapLayerRow>
          </div>
        </div>
        {/* LayerPanel — sibling outside overflow-hidden so its dropdown can overflow upward.
            No blur here: it would tie the dropdown to the button instead of the row. */}
        <div className="border border-l-0 border-neutral-300 dark:border-neutral-600 bg-white/90 dark:bg-neutral-800/90 rounded-r-lg flex-shrink-0">
          <LayerPanel {...panelProps} />
        </div>
      </div>
      {baseStylesCollapsed && (
        <div
          ref={collapsedRowRef}
          className="absolute bottom-[var(--map-controls-bottom,1rem)] left-4 z-20 flex max-w-[calc(100%-2rem)] items-end gap-1"
        >
          {layerMenuOpen && <div className="fixed inset-0 z-[9]" onClick={() => setLayerMenuOpen(false)} />}
          <div className="relative min-w-0">
            <button
              onClick={() => setLayerMenuOpen(o => !o)}
              className="flex max-w-full items-center gap-1.5 px-2.5 py-1 text-xs font-medium rounded-lg border border-neutral-300 dark:border-neutral-600 bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm shadow-md text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-700 cursor-pointer transition-colors"
            >
              <span className="max-w-32 truncate">
                {selectedBaseLayer ? <MapLayerLabel layer={selectedBaseLayer} /> : selectedKey}
              </span>
              <svg
                className={`w-3 h-3 shrink-0 transition-transform ${layerMenuOpen ? 'rotate-180' : ''}`}
                viewBox="0 0 20 20"
                fill="currentColor"
              >
                <path
                  fillRule="evenodd"
                  d="M5.23 7.21a.75.75 0 011.06.02L10 11.168l3.71-3.938a.75.75 0 111.08 1.04l-4.25 4.5a.75.75 0 01-1.08 0l-4.25-4.5a.75.75 0 01.02-1.06z"
                  clipRule="evenodd"
                />
              </svg>
            </button>
            {layerMenuOpen && (
              <div className="absolute bottom-full mb-1 left-0 flex flex-col rounded-lg border border-neutral-300 dark:border-neutral-600 bg-white/95 dark:bg-neutral-800/95 backdrop-blur-sm shadow-lg w-max min-w-full max-w-[min(16rem,var(--map-inner-width,100vw))] max-h-[max(0px,calc(var(--map-height,80dvh)-var(--map-controls-bottom,1rem)-var(--map-layer-row-height,2rem)-1rem))] overflow-y-auto z-10">
                <MapLayerSections layers={choices} headingClassName="px-3 pt-1.5 pb-0.5">
                  {layer => renderOption(layer, true)}
                </MapLayerSections>
              </div>
            )}
          </div>
          <LayerPanel buttonRounded {...panelProps} />
        </div>
      )}
    </>
  )
}
