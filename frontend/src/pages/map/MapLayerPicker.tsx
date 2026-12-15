import { useEffect, useState, type RefObject } from 'react'
import { useTranslation } from 'react-i18next'
import { displayMapLayerName } from '@/lib/i18nDisplay'
import type { BaseStyle } from '@/lib/mapStyles'
import { LayerPanel, type LayerPanelProps } from '@/components/LayerPanel'
import type { UseBaseMapStyleMergedResult } from '@/hooks/useBaseMapStyle'

interface MapLayerPickerProps {
  catalog: UseBaseMapStyleMergedResult
  baseStyle: BaseStyle
  setBaseStyle: (style: BaseStyle) => void
  panel: LayerPanelProps
  baseStylesCollapsed: boolean
  baseStylesFullRowRef: RefObject<HTMLDivElement | null>
}

export function MapLayerPicker({
  catalog,
  baseStyle,
  setBaseStyle,
  panel,
  baseStylesCollapsed,
  baseStylesFullRowRef,
}: MapLayerPickerProps) {
  const { t } = useTranslation()
  const { layer: selectedBaseLayer, baseLayers, disabledLayers } = catalog

  const [layerMenuOpen, setLayerMenuOpen] = useState(false)
  const [layerPanelOpen, setLayerPanelOpen] = useState(false)
  // Reset panel open state when layout switches between wide and collapsed variants
  useEffect(() => {
    setLayerPanelOpen(false)
  }, [baseStylesCollapsed])

  const panelProps = { ...panel, open: layerPanelOpen, onOpenChange: setLayerPanelOpen }

  function renderOptions(compact: boolean) {
    const size = compact ? 'px-3 py-1.5 text-left' : 'flex-shrink-0 px-2.5 py-1'
    return (
      <>
        {baseLayers.map(layer => {
          const layerLabel = displayMapLayerName(layer, t)
          return (
            <button
              key={layer.key}
              onClick={() => {
                setBaseStyle(layer.key)
                if (compact) setLayerMenuOpen(false)
              }}
              aria-label={layer.is_system ? layerLabel : t('map.ownMapAria', { name: layerLabel })}
              className={`flex items-center gap-1 ${size} text-xs font-medium transition-colors cursor-pointer ${
                (selectedBaseLayer?.key ?? baseStyle) === layer.key
                  ? 'bg-accent-DEFAULT text-white'
                  : 'text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-700'
              }`}
            >
              {!layer.is_system && (
                /* User-layer indicator: small person silhouette (Lucide User outline) */
                <svg
                  className="w-3 h-3 flex-shrink-0 opacity-70"
                  viewBox="0 0 24 24"
                  fill="none"
                  stroke="currentColor"
                  strokeWidth="2"
                  strokeLinecap="round"
                  strokeLinejoin="round"
                  aria-hidden="true"
                >
                  <circle cx="12" cy="8" r="4" />
                  <path d="M4 20c0-4 3.6-7 8-7s8 3 8 7" />
                </svg>
              )}
              {layerLabel}
            </button>
          )
        })}
        {/* Capability-missing base layers: shown grayed-out so users know they exist */}
        {disabledLayers
          .filter(d => d.layer.role === 'base')
          .map(({ layer, missingCapability }) => (
            <button
              key={layer.key}
              disabled
              title={t('map.requiresCapability', { capability: missingCapability })}
              className={`${size} text-xs font-medium opacity-40 cursor-not-allowed text-neutral-600 dark:text-neutral-300`}
            >
              {displayMapLayerName(layer, t)}
            </button>
          ))}
      </>
    )
  }
  return (
    <>
      {/* Base style selector: full row when wide, dropdown when narrow */}
      {/* max-w + overflow-x-auto: prevents clipping in the parent overflow-hidden map container */}
      <div
        ref={baseStylesFullRowRef}
        aria-hidden={baseStylesCollapsed || undefined}
        className={`absolute bottom-4 left-4 z-10 max-w-[calc(100%-2rem)] flex items-stretch shadow-md ${baseStylesCollapsed ? 'invisible pointer-events-none' : ''}`}
      >
        {/* Scrollable base-layer area — overflow-hidden kept here so LayerPanel can overflow upward */}
        <div className="rounded-l-lg overflow-hidden border border-neutral-300 dark:border-neutral-600 bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm flex-shrink min-w-0">
          <div className="flex overflow-x-auto [scrollbar-width:none] [&::-webkit-scrollbar]:hidden">
            {renderOptions(false)}
          </div>
        </div>
        {/* LayerPanel — sibling outside overflow-hidden so its dropdown can overflow upward */}
        <div className="border border-l-0 border-neutral-300 dark:border-neutral-600 bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm rounded-r-lg flex-shrink-0">
          <LayerPanel {...panelProps} />
        </div>
      </div>
      {baseStylesCollapsed && (
        <div className="absolute bottom-4 left-4 z-10 flex items-end gap-1">
          {layerMenuOpen && <div className="fixed inset-0 z-[9]" onClick={() => setLayerMenuOpen(false)} />}
          <div className="relative">
            <button
              onClick={() => setLayerMenuOpen(o => !o)}
              className="flex items-center gap-1.5 px-2.5 py-1 text-xs font-medium rounded-lg border border-neutral-300 dark:border-neutral-600 bg-white/90 dark:bg-neutral-800/90 backdrop-blur-sm shadow-md text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-700 cursor-pointer transition-colors"
            >
              {selectedBaseLayer ? displayMapLayerName(selectedBaseLayer, t) : baseStyle}
              <svg
                className={`w-3 h-3 transition-transform ${layerMenuOpen ? 'rotate-180' : ''}`}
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
              <div className="absolute bottom-full mb-1 left-0 flex flex-col rounded-lg border border-neutral-300 dark:border-neutral-600 bg-white/95 dark:bg-neutral-800/95 backdrop-blur-sm shadow-lg overflow-hidden min-w-[6rem] z-10">
                {renderOptions(true)}
              </div>
            )}
          </div>
          <LayerPanel panelAlign="left" buttonRounded {...panelProps} />
        </div>
      )}
    </>
  )
}
