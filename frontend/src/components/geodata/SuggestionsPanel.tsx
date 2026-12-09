// Suggestions of the Daten tab: catalogue countries in which activities start
// outside every area with map data. Each offers to add the country with the
// analysis preset (or, when an area of it without map data exists, to change
// that area), and a rectangle around the admin's own activities there. The
// list is computed on the server and can take a while, so the section loads
// in the background and opens by itself once it has suggestions or failed.
import { useId, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { ChevronDown, ChevronRight } from 'lucide-react'
import {
  GEODATA_SUGGESTIONS_KEY,
  GEO_SUGGESTIONS_TIMEOUT,
  type GeoBBox,
  type GeoSuggestion,
  fetchGeodataSuggestions,
  geodataApiErrorCode,
} from '@/api/geodata'
import { fitPrefillRectangle } from './AreaDialog'
import { BBOX_MAX_LAT, BBOX_MAX_LON } from './BBoxPicker'
import { regionName } from './geodataLabels'

const buttonClass =
  'px-2.5 py-1 rounded-md text-xs font-medium border border-neutral-300 dark:border-neutral-700 text-neutral-700 dark:text-neutral-200 hover:bg-neutral-100 dark:hover:bg-neutral-800 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed whitespace-nowrap'
const linkButtonClass =
  'underline underline-offset-2 cursor-pointer hover:text-neutral-800 dark:hover:text-neutral-200 disabled:cursor-not-allowed disabled:opacity-50'

/** Margin in degrees around the admin's own activities. */
export const SUGGESTION_MARGIN_DEG = 0.2

/** Decimals of the rectangle's coordinates (as drawn on the map, about 100 m). */
const DECIMALS = 3

// Float noise (84.1 − 0.2 = 83.8999…) must not move a coordinate by a step.
const scaled = (n: number) => Math.round(n * 10 ** DECIMALS * 1e6) / 1e6
const floorTo = (n: number) => Math.floor(scaled(n)) / 10 ** DECIMALS
const ceilTo = (n: number) => Math.ceil(scaled(n)) / 10 ** DECIMALS

/**
 * Rectangle around `own` plus the margin, rounded outward and cut to the
 * coordinate range; when it is larger than an area may be, it is shrunk
 * around its centre (`clamped`). Null when no valid rectangle results.
 */
export function rectangleAround(own: GeoBBox, maxSqDeg: number): { bbox: GeoBBox; clamped: boolean } | null {
  const grown: GeoBBox = {
    min_lon: Math.max(-BBOX_MAX_LON, floorTo(own.min_lon - SUGGESTION_MARGIN_DEG)),
    min_lat: Math.max(-BBOX_MAX_LAT, floorTo(own.min_lat - SUGGESTION_MARGIN_DEG)),
    max_lon: Math.min(BBOX_MAX_LON, ceilTo(own.max_lon + SUGGESTION_MARGIN_DEG)),
    max_lat: Math.min(BBOX_MAX_LAT, ceilTo(own.max_lat + SUGGESTION_MARGIN_DEG)),
  }
  return fitPrefillRectangle(grown, maxSqDeg)
}

export interface SuggestionsPanelProps {
  /** Areas can be added or changed right now. */
  canAdd: boolean
  /** Setting geodata.max_bbox_sq_deg. */
  maxSqDeg: number
  /** Opens the add dialog with the country selected. */
  onAddCountry: (suggestion: GeoSuggestion) => void
  /** Opens the add dialog on the rectangle tab around the admin's own activities. */
  onAddRectangle: (suggestion: GeoSuggestion, bbox: GeoBBox, clamped: boolean) => void
  /** Opens the edit dialog of the country's existing area without map data. */
  onEditArea: (areaId: string) => void
}

function SuggestionRow({
  suggestion: s,
  canAdd,
  maxSqDeg,
  onAddCountry,
  onAddRectangle,
  onEditArea,
}: SuggestionsPanelProps & { suggestion: GeoSuggestion }) {
  const { t } = useTranslation()
  const name = regionName({ id: s.region_id, iso: s.iso, label: s.label })
  const counts: string[] = []
  if (s.own_activities > 0) counts.push(t('geodata.suggestions.own', { count: s.own_activities }))
  if (s.other_users > 0) counts.push(t('geodata.suggestions.others', { count: s.other_users }))
  const rectangle = s.own_bbox ? rectangleAround(s.own_bbox, maxSqDeg) : null
  return (
    <li className="flex flex-wrap items-start justify-between gap-2 py-2">
      <div className="min-w-0">
        <p className="text-sm font-medium text-neutral-800 dark:text-neutral-200">{name}</p>
        <p className="text-xs text-neutral-500 dark:text-neutral-400">{counts.join(' · ')}</p>
        {s.area_id && (
          <p className="text-xs text-neutral-500 dark:text-neutral-400">
            {t('geodata.suggestions.areaWithoutMapData')}
          </p>
        )}
      </div>
      <div className="flex flex-wrap gap-1.5">
        {s.area_id ? (
          <button
            type="button"
            className={buttonClass}
            disabled={!canAdd}
            aria-label={t('geodata.suggestions.editFeaturesFor', { region: name })}
            onClick={() => s.area_id && onEditArea(s.area_id)}
          >
            {t('geodata.actions.editFeatures')}
          </button>
        ) : (
          <button
            type="button"
            className={buttonClass}
            disabled={!canAdd}
            aria-label={t('geodata.suggestions.addCountryFor', { region: name })}
            onClick={() => onAddCountry(s)}
          >
            {t('geodata.suggestions.addCountry')}
          </button>
        )}
        {rectangle && (
          <button
            type="button"
            className={buttonClass}
            disabled={!canAdd}
            aria-label={t('geodata.suggestions.aroundOwnFor', { region: name })}
            onClick={() => onAddRectangle(s, rectangle.bbox, rectangle.clamped)}
          >
            {t('geodata.suggestions.aroundOwn')}
          </button>
        )}
      </div>
    </li>
  )
}

export default function SuggestionsPanel(props: SuggestionsPanelProps) {
  const { t } = useTranslation()
  const contentId = useId()
  // null: not toggled yet, the section opens by itself once it has
  // suggestions or its computation failed (the failure and the retry are
  // inside; a closed section would hide them).
  const [toggled, setToggled] = useState<boolean | null>(null)
  const query = useQuery({
    queryKey: GEODATA_SUGGESTIONS_KEY,
    queryFn: fetchGeodataSuggestions,
    // The server caches the result for some minutes; a refused or timed out
    // computation is retried on request only.
    staleTime: 5 * 60_000,
    retry: false,
  })
  const suggestions = query.data ?? []
  const open = toggled ?? (suggestions.length > 0 || query.isError)
  const timedOut = query.isError && geodataApiErrorCode(query.error) === GEO_SUGGESTIONS_TIMEOUT

  return (
    <section className="rounded-xl border border-neutral-200 dark:border-neutral-800">
      <button
        type="button"
        className="flex w-full items-center gap-1.5 px-4 py-3 text-left text-sm font-medium text-neutral-800 dark:text-neutral-200 cursor-pointer"
        aria-expanded={open}
        aria-controls={contentId}
        onClick={() => setToggled(!open)}
      >
        {open ? <ChevronDown size={15} aria-hidden="true" /> : <ChevronRight size={15} aria-hidden="true" />}
        {t('geodata.suggestions.title')}
        {suggestions.length > 0 && (
          <span className="font-normal text-neutral-500 dark:text-neutral-400">({suggestions.length})</span>
        )}
      </button>
      <div id={contentId} hidden={!open} className="space-y-2 px-4 pb-4">
        {open && (
          <>
            <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('geodata.suggestions.description')}</p>
            {query.isPending ? (
              <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('geodata.suggestions.loading')}</p>
            ) : query.isError ? (
              <p role="alert" className="text-xs text-amber-700 dark:text-amber-400">
                {timedOut ? t('geodata.suggestions.timeout') : t('geodata.suggestions.loadError')}{' '}
                <button
                  type="button"
                  className={linkButtonClass}
                  disabled={query.isFetching}
                  onClick={() => void query.refetch()}
                >
                  {t('geodata.actions.retry')}
                </button>
              </p>
            ) : suggestions.length === 0 ? (
              <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('geodata.suggestions.empty')}</p>
            ) : (
              <ul
                aria-label={t('geodata.suggestions.title')}
                className="divide-y divide-neutral-200 dark:divide-neutral-800"
              >
                {suggestions.map(s => (
                  <SuggestionRow key={s.region_id} suggestion={s} {...props} />
                ))}
              </ul>
            )}
          </>
        )}
      </div>
    </section>
  )
}
