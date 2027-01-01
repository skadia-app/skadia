import { useRef, useEffect, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useEscapeKey } from '@/hooks/useEscapeKey'
import { applyMapStyle } from '@/lib/applyMapStyle'
import * as maplibregl from '@/lib/maplibre'
import { mapRequestTransform } from '@/lib/mapRequestTransform'
import 'maplibre-gl/dist/maplibre-gl.css'
import { type SummitVisit } from '@/api/summits'
import SummitActivityList from './SummitActivityList'
import { ELEV_CLASSES, summitKind, type ElevClass } from './summitConstants'
import { useBaseMapStyle } from '@/hooks/useBaseMapStyle'
import { useSummitActivities } from '@/hooks/useSummitActivities'
import { attachSummitClusterLayers, type SummitClusterLayers } from './summitClusterLayers'
import { useSummitCollection } from '@/hooks/useSummitCollection'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { elevationInputUnit, elevationToDisplayValue, type UnitFormatOptions } from '@/lib/units'
import { fmtNumber } from '@/lib/format'

interface SummitMapFullscreenProps {
  initialSelected?: SummitVisit | null
  initialElevClass?: ElevClass
  initialCountry?: string
  initialYear?: string
  /** Show passes and saddles next to summits (the collection page toggle). */
  showPasses?: boolean
  /** View the map opens with instead of the default one. A selected summit sets the center. */
  initialCamera?: Pick<maplibregl.MapOptions, 'center' | 'zoom' | 'bearing' | 'pitch' | 'roll'>
  /** Key of the base map, instead of the default one of the user. */
  baseLayer?: string
  onClose: () => void
}

function formatElevationClassLabel(cls: ElevClass, defaultLabel: string, options: UnitFormatOptions): string {
  if (cls.min == null) return defaultLabel
  const formatter = (value: number) => fmtNumber(value, 0, options.locale)
  const unit = elevationInputUnit(options.units)
  const minDisplay = formatter(Math.round(elevationToDisplayValue(cls.min, options.units)))
  if (cls.max == null) return `${minDisplay}+ ${unit}`
  const maxDisplay = formatter(Math.round(elevationToDisplayValue(cls.max, options.units)))
  return `${minDisplay}-${maxDisplay} ${unit}`
}

export default function SummitMapFullscreen({
  initialSelected,
  initialElevClass,
  initialCountry,
  initialYear,
  showPasses = true,
  initialCamera,
  baseLayer,
  onClose,
}: SummitMapFullscreenProps) {
  const { t } = useTranslation()
  const { options } = useUnitFormatters()
  const mapContainer = useRef<HTMLDivElement>(null)
  const mapRef = useRef<maplibregl.Map | null>(null)
  const initialCameraRef = useRef(
    initialSelected?.lat != null && initialSelected.lng != null
      ? { zoom: 12, ...initialCamera, center: [initialSelected.lng, initialSelected.lat] as [number, number] }
      : initialCamera,
  )
  const clusterLayersRef = useRef<SummitClusterLayers | null>(null)

  const [elevClass, setElevClass] = useState<ElevClass>(initialElevClass ?? ELEV_CLASSES[0])
  const [countryFilter, setCountryFilter] = useState(initialCountry ?? '')
  const [yearFilter, setYearFilter] = useState(initialYear ?? '')
  const [selectedSummit, setSelectedSummit] = useState<SummitVisit | null>(initialSelected ?? null)

  useEscapeKey(onClose)

  const {
    displaySummits: entries,
    availableCountries,
    availableYears,
  } = useSummitCollection({
    countryFilter,
    elevClass,
    yearFilter,
  })
  const summitCount = entries.filter(s => summitKind(s) === 'summit').length
  const passCount = entries.length - summitCount
  const displaySummits = useMemo(
    () => (showPasses ? entries : entries.filter(s => summitKind(s) === 'summit')),
    [entries, showPasses],
  )
  const displaySummitsRef = useRef(displaySummits)
  const selectedSummitRef = useRef(selectedSummit)
  displaySummitsRef.current = displaySummits
  selectedSummitRef.current = selectedSummit

  const { style: mapStyle, styleKey } = useBaseMapStyle({ selectedKey: baseLayer })
  const mapStyleRef = useRef(mapStyle)
  const styleKeyRef = useRef(styleKey)
  mapStyleRef.current = mapStyle
  styleKeyRef.current = styleKey
  const hasStyle = mapStyle !== null
  const appliedStyleKeyRef = useRef<string | null>(null)

  // Initialize MapLibre
  useEffect(() => {
    const initStyle = mapStyleRef.current
    if (!mapContainer.current || mapRef.current || !initStyle) return
    appliedStyleKeyRef.current = styleKeyRef.current
    const map = new maplibregl.Map({
      container: mapContainer.current,
      style: initStyle,
      center: [11.4, 47.3],
      zoom: 7,
      ...initialCameraRef.current,
      transformRequest: mapRequestTransform,
    })
    map.addControl(new maplibregl.NavigationControl(), 'top-right')
    const clusterLayers = attachSummitClusterLayers(map, summit => {
      setSelectedSummit(summit)
      map.easeTo({ center: [summit.lng!, summit.lat!] })
    })
    clusterLayers.setSummits(displaySummitsRef.current, selectedSummitRef.current)
    clusterLayersRef.current = clusterLayers
    mapRef.current = map
    return () => {
      clusterLayers.destroy()
      clusterLayersRef.current = null
      map.remove()
      mapRef.current = null
    }
    // hasStyle flips false -> true once layers+capabilities finish loading; mapRef.current guard prevents re-init.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [hasStyle])

  useEffect(() => {
    applyMapStyle(mapRef.current, mapStyle, styleKey, appliedStyleKeyRef)
  }, [mapStyle, styleKey])

  // Update the drawn entries when filters or the selection change
  useEffect(() => {
    clusterLayersRef.current?.setSummits(displaySummits, selectedSummit)
  }, [displaySummits, selectedSummit])

  return (
    <div className="fixed inset-0 z-50 flex flex-col md:flex-row bg-black overflow-hidden">
      {/* Map */}
      <div ref={mapContainer} className="flex-1 h-[60vh] md:h-full" />

      {/* Panel: horizontal bottom strip on mobile, right side on desktop */}
      <div
        className="w-full md:w-80 md:flex-none h-[40vh] md:h-full bg-white dark:bg-neutral-900
                      border-t md:border-t-0 md:border-l border-neutral-200 dark:border-neutral-800
                      flex flex-col overflow-hidden"
      >
        {/* Panel header */}
        <div className="flex items-center justify-between p-4 border-b border-neutral-200 dark:border-neutral-800">
          <span className="text-sm font-semibold text-neutral-700 dark:text-neutral-300">
            {t('summitCollection.title')}
          </span>
          <button
            onClick={onClose}
            className="cursor-pointer p-1 rounded-lg hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors"
            title={t('common.close')}
          >
            <svg className="w-5 h-5 text-neutral-500" viewBox="0 0 20 20" fill="currentColor">
              <path d="M6.28 5.22a.75.75 0 00-1.06 1.06L8.94 10l-3.72 3.72a.75.75 0 101.06 1.06L10 11.06l3.72 3.72a.75.75 0 101.06-1.06L11.06 10l3.72-3.72a.75.75 0 00-1.06-1.06L10 8.94 6.28 5.22z" />
            </svg>
          </button>
        </div>

        {/* Filters */}
        <div className="p-4 border-b border-neutral-200 dark:border-neutral-800 space-y-3">
          {/* Elevation classes */}
          <div className="flex flex-wrap gap-1">
            {ELEV_CLASSES.map(cls => (
              <button
                key={cls.id}
                onClick={() => setElevClass(cls)}
                className={`px-2.5 py-1 rounded text-xs font-medium cursor-pointer transition-colors ${
                  elevClass.id === cls.id
                    ? 'bg-accent-DEFAULT text-white'
                    : 'bg-neutral-100 dark:bg-neutral-800 text-neutral-600 dark:text-neutral-400 hover:bg-neutral-200 dark:hover:bg-neutral-700'
                }`}
              >
                {formatElevationClassLabel(cls, t(cls.labelKey), options)}
              </button>
            ))}
          </div>

          {/* Country filter */}
          {availableCountries.length > 1 && (
            <select
              value={countryFilter}
              onChange={e => setCountryFilter(e.target.value)}
              className="w-full rounded border border-neutral-300 dark:border-neutral-700
                         bg-white dark:bg-neutral-800 px-2 py-1.5 text-xs
                         text-neutral-700 dark:text-neutral-300 focus:outline-none"
            >
              <option value="">{t('summitCollection.filters.allCountries')}</option>
              {availableCountries.map(c => (
                <option key={c} value={c}>
                  {c}
                </option>
              ))}
            </select>
          )}

          {/* Year filter */}
          {availableYears.length > 0 && (
            <select
              value={yearFilter}
              onChange={e => setYearFilter(e.target.value)}
              className="w-full rounded border border-neutral-300 dark:border-neutral-700
                         bg-white dark:bg-neutral-800 px-2 py-1.5 text-xs
                         text-neutral-700 dark:text-neutral-300 focus:outline-none"
            >
              <option value="">{t('summitCollection.filters.allYears')}</option>
              {availableYears.map(y => (
                <option key={y} value={y}>
                  {y}
                </option>
              ))}
            </select>
          )}

          <div className="text-xs text-neutral-400">
            <div>{t('summitCollection.map.summitCount', { count: summitCount })}</div>
            {showPasses && passCount > 0 && (
              <div>{t('summitCollection.stats.plusPassesAndSaddles', { count: passCount })}</div>
            )}
          </div>
        </div>

        {/* Summit detail area (scrollable) */}
        <div className="flex-1 overflow-y-auto p-4">
          {selectedSummit ? (
            <SelectedSummit summit={selectedSummit} year={yearFilter ? Number(yearFilter) : undefined} />
          ) : (
            <div className="text-sm text-neutral-400 text-center mt-8">{t('summitCollection.map.clickForDetails')}</div>
          )}
        </div>
      </div>
    </div>
  )
}

interface SelectedSummitProps {
  summit: SummitVisit
  year?: number
}

function SelectedSummit({ summit, year }: SelectedSummitProps) {
  const { t } = useTranslation()
  const { formatElevation } = useUnitFormatters()
  const kind = summitKind(summit)
  // summit.visit_count is that of the year chosen when the summit was selected.
  const visitCount = useSummitActivities(summit, year).data?.length
  return (
    <div className="space-y-4">
      {/* Summit header */}
      <div>
        <div className="flex items-center gap-2">
          <svg
            className="w-5 h-5 text-accent-DEFAULT shrink-0"
            viewBox="0 0 24 24"
            fill="none"
            stroke="currentColor"
            strokeWidth={2}
          >
            <path strokeLinecap="round" strokeLinejoin="round" d="M3 20l6.5-11L13 15l4-6 4 11H3z" />
          </svg>
          <h3 className="font-semibold text-neutral-900 dark:text-neutral-100 truncate">{summit.name}</h3>
          {kind !== 'summit' && (
            <span className="rounded-full bg-orange-100 dark:bg-orange-900/40 px-2 py-0.5 text-[11px] font-medium text-orange-700 dark:text-orange-300">
              {t(kind === 'saddle' ? 'summitCollection.kind.saddle' : 'summitCollection.kind.pass')}
            </span>
          )}
        </div>
        <div className="text-sm text-neutral-500 dark:text-neutral-400 mt-1 pl-7 flex gap-3">
          {summit.elevation_m != null && <span>{formatElevation(summit.elevation_m)}</span>}
          {visitCount != null && <span>{t('summitCollection.map.visitedTimes', { count: visitCount })}</span>}
        </div>
      </div>

      {/* Activity list */}
      <div>
        <h4 className="text-xs font-medium text-neutral-500 dark:text-neutral-400 uppercase tracking-wide mb-2">
          {t('summitCollection.activities.title')}
        </h4>
        <SummitActivityList summit={summit} year={year} />
      </div>
    </div>
  )
}
