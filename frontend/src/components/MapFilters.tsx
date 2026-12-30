import { memo, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useDateRangeCalendar } from '@/hooks/useDateRangeCalendar'
import { DayPicker } from 'react-day-picker'
import 'react-day-picker/style.css'
import { MonthYearCaption } from '@/components/DateRangePicker'
import { ActivityFilters } from '@/components/map/ActivityFilters'
import { defaultMapFilters, type MapFilterState, type ViewMode } from '@/lib/mapFilterState'
import type { SportOption } from '@/lib/sportOptions'
import { groupColorPatch, type SportColorPatch } from '@/lib/sportColors'
import { sportsInCategory } from '@/lib/sportTaxonomy'
import { filterToExistingSports, getAllSportKeys, getOptionKey } from '@/lib/sportOptions'
import { useSportColorEditor } from '@/components/useSportColorEditor'
import { sportFilterOptionsForPreset } from '@/lib/sportFilterPresets'
import { filterBySportStats } from '@/hooks/useSportTypeStats'
import ColorPicker from '@/components/ColorPicker'
import Toggle from '@/components/Toggle'
import { dateFnsLocaleForLanguage } from '@/lib/format'
import type { SegmentColorConfig, SegmentsOverlayFilters } from '@/components/map/SegmentsOverlay'
import { DEFAULT_SEGMENT_COLORS } from '@/components/map/SegmentsOverlay'
import { supportedLanguageFrom } from '@/i18n/localizedString'

// Some map groups split a category (e.g. swimming) or combine several.
// Only a complete, selected taxonomy category may set an inheritable color.
function colorTarget(group: SportOption, used: SportOption[], full: SportOption[]) {
  const shown = group.children ?? [group]
  const keys = shown.map(getOptionKey)
  const usedGroup = used.find(option => option.value === group.value)
  // Sports of which the selection hides no used entry.
  const wholeSports = [...new Set(shown.map(leaf => leaf.value))].filter(sport =>
    (usedGroup?.children ?? [group]).every(leaf => leaf.value !== sport || keys.includes(getOptionKey(leaf))),
  )
  const members = sportsInCategory(group.value)
  const leaves = full.find(option => option.value === group.value)?.children ?? []
  const projected = new Set(leaves.map(leaf => leaf.value))
  const complete =
    group.children?.length === usedGroup?.children?.length &&
    members.length > 0 &&
    members.length === projected.size &&
    members.every(member => projected.has(member.sportType))
  return { group, keys, wholeSports, category: complete ? group.value : undefined }
}

interface Props {
  filters: MapFilterState
  panelVisible?: boolean
  previewColors: SportColorPatch['colors'] | null
  onColorPreview: (colors: SportColorPatch['colors'] | null) => void
  onChange: (filters: MapFilterState) => void
  forceDark?: boolean
  viewMode?: ViewMode
  areaSearch?: boolean
  /** When true, renders as a flex column child (no absolute positioning). */
  docked?: boolean
  showSegmentsOverlay?: boolean
  segmentFilters?: SegmentsOverlayFilters
  onSegmentFiltersChange?: (filters: SegmentsOverlayFilters) => void
  mouseCoordinates?: { enabled: boolean; setEnabled: (enabled: boolean) => void }
  segmentColors?: Partial<SegmentColorConfig>
  onSegmentColorsChange?: (colors: Partial<SegmentColorConfig>) => void
}

function DateControls({
  filters,
  onChange,
  picker,
  calendar,
}: Pick<Props, 'filters' | 'onChange'> & {
  picker: ReturnType<typeof useDateRangeCalendar>
  calendar: React.ReactNode
}) {
  const { t } = useTranslation()
  function edit(field: 'dateFrom' | 'dateTo', value: string) {
    picker.close()
    onChange({ ...filters, [field]: value })
  }
  return (
    <div>
      <div className="text-xs font-medium text-neutral-500 dark:text-neutral-400 mb-2">
        {t('map.filters.dateRange')}
      </div>
      <div className="space-y-2">
        <input
          type="date"
          aria-label={t('map.compare.from')}
          value={filters.dateFrom}
          onChange={e => edit('dateFrom', e.target.value)}
          className="w-full border border-neutral-300 dark:border-neutral-700 rounded-lg px-3 py-1.5 text-sm bg-white dark:bg-neutral-900 text-neutral-900 dark:text-neutral-100 focus:ring-2 focus:ring-accent-DEFAULT focus:border-transparent"
        />
        <input
          type="date"
          aria-label={t('map.compare.to')}
          value={filters.dateTo}
          onChange={e => edit('dateTo', e.target.value)}
          className="w-full border border-neutral-300 dark:border-neutral-700 rounded-lg px-3 py-1.5 text-sm bg-white dark:bg-neutral-900 text-neutral-900 dark:text-neutral-100 focus:ring-2 focus:ring-accent-DEFAULT focus:border-transparent"
        />
      </div>
      <div className="mt-2 flex gap-1">
        <button
          type="button"
          ref={picker.triggerRef}
          aria-expanded={picker.open}
          onClick={picker.toggle}
          className={`min-w-0 flex-1 text-left px-2.5 py-1.5 text-xs rounded-lg border cursor-pointer transition-colors focus-visible:ring-2 focus-visible:ring-accent-DEFAULT ${
            picker.open
              ? 'border-accent-DEFAULT bg-accent-100 dark:bg-accent-DEFAULT/15 text-accent-DEFAULT'
              : 'border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-800 text-neutral-700 dark:text-neutral-300 hover:border-neutral-300 dark:hover:border-neutral-600'
          }`}
        >
          {t('map.filters.chooseDateRange')}
        </button>
        {(filters.dateFrom || filters.dateTo) && (
          <button
            type="button"
            aria-label={t('map.filters.clearDateRange')}
            onClick={() => {
              picker.close()
              picker.reset()
            }}
            className="min-w-8 pointer-coarse:min-w-11 rounded-lg text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 cursor-pointer focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
          >
            &#x2715;
          </button>
        )}
      </div>
      {calendar && picker.open && <div className="overflow-auto">{calendar}</div>}
    </div>
  )
}

function MapFilters({
  filters,
  panelVisible: visible = true,
  previewColors,
  onColorPreview,
  onChange,
  forceDark,
  viewMode = 'tracks',
  areaSearch = false,
  docked = false,
  showSegmentsOverlay,
  segmentFilters,
  onSegmentFiltersChange,
  segmentColors,
  onSegmentColorsChange,
  mouseCoordinates,
}: Props) {
  const { t, i18n } = useTranslation()
  const panelVisible = areaSearch || visible
  const language = supportedLanguageFrom(i18n.language)
  const mapFilterOptions = useMemo(() => sportFilterOptionsForPreset('MAP_PANEL_GPS', language), [language])
  const allSportKeys = useMemo(() => getAllSportKeys(mapFilterOptions), [mapFilterOptions])
  const [collapsed, setCollapsed] = useState(false)
  const [expandedColorGroups, setExpandedColorGroups] = useState<Set<string>>(new Set())
  const { colorPicker, groupColorPicker, saveColors, stats, statsHint } = useSportColorEditor(
    previewColors,
    onColorPreview,
  )
  const colorTargets = useMemo(() => {
    const usedOptions = filterBySportStats(mapFilterOptions, stats)
    const selected = filters.sportTypes
    const visible = selected ? filterToExistingSports(usedOptions, selected) : usedOptions
    return visible.map(group => colorTarget(group, usedOptions, mapFilterOptions))
  }, [stats, filters.sportTypes, mapFilterOptions])
  const allSelected = filters.sportTypes === null || allSportKeys.every(k => filters.sportTypes!.has(k))

  const picker = useDateRangeCalendar({
    // One-sided limits belong to the direct inputs. Only a complete range
    // represents a previous calendar selection.
    dateFrom: filters.dateTo ? filters.dateFrom : '',
    dateTo: filters.dateFrom ? filters.dateTo : '',
    onChange: (dateFrom, dateTo) => onChange({ ...filters, dateFrom, dateTo }),
  })
  const calendar = (
    <DayPicker
      {...picker.selection}
      numberOfMonths={areaSearch ? 1 : 2}
      hideNavigation={areaSearch}
      locale={dateFnsLocaleForLanguage(language)}
      components={{ MonthCaption: MonthYearCaption }}
      className={areaSearch ? 'py-2 text-sm [--rdp-day-width:2.5rem]' : 'p-3 text-sm'}
    />
  )
  return (
    <div
      className={
        docked
          ? `h-full w-full${forceDark ? ' dark' : ''}`
          : `absolute top-3 right-4 z-10 w-64${forceDark ? ' dark' : ''}`
      }
      ref={picker.ref}
    >
      {!areaSearch && picker.open && (
        <div className="absolute top-0 right-full mr-2 z-50 bg-white dark:bg-neutral-900 border border-neutral-200 dark:border-neutral-700 rounded-xl shadow-xl overflow-hidden">
          {calendar}
        </div>
      )}
      <div
        className={
          docked
            ? 'h-full bg-white dark:bg-neutral-900 overflow-y-auto flex flex-col'
            : 'rounded-xl border border-neutral-200 dark:border-neutral-800 bg-white/95 dark:bg-neutral-900/95 backdrop-blur-sm shadow-lg overflow-hidden max-h-[calc(100vh-6rem)] flex flex-col'
        }
      >
        {/* Header */}
        <button
          onClick={() => {
            picker.close()
            setCollapsed(!collapsed)
          }}
          className="w-full flex items-center justify-between px-4 py-2.5 text-sm font-medium text-neutral-900 dark:text-neutral-100 hover:bg-neutral-50 dark:hover:bg-neutral-800/50 transition-colors cursor-pointer"
        >
          <span>{t('map.filters.title')}</span>
          <svg
            className={`w-4 h-4 text-neutral-400 transition-transform ${collapsed ? '-rotate-90' : ''}`}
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

        {!collapsed && (
          <div className="overflow-y-auto flex-1 px-4 pb-4 space-y-4 border-t border-neutral-100 dark:border-neutral-800">
            {/* An area search also uses activity filters over Terra Incognita. */}
            {
              (areaSearch || viewMode !== 'terra_incognita') && (
                <>
                  <ActivityFilters filters={filters} onChange={onChange}>
                    <DateControls
                      filters={filters}
                      onChange={onChange}
                      picker={picker}
                      calendar={areaSearch ? calendar : null}
                    />
                  </ActivityFilters>
                  {/* Track colors / Heatmap color */}
                  <div>
                    <div className="flex items-center justify-between mb-2">
                      <span className="text-xs font-medium text-neutral-500 dark:text-neutral-400">
                        {t('map.filters.colors')}
                      </span>
                    </div>

                    {viewMode === 'heatmap' ? (
                      <div className="flex items-center gap-2">
                        <label className="text-xs text-neutral-600 dark:text-neutral-400 flex-1">
                          {t('map.filters.heatmapColor')}
                        </label>
                        {filters.heatmapColor !== '#F97316' && (
                          <button
                            onClick={() => onChange({ ...filters, heatmapColor: '#F97316' })}
                            className="text-xs text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-300 cursor-pointer"
                            title={t('map.filters.resetDefault')}
                          >
                            ↺
                          </button>
                        )}
                        <ColorPicker
                          value={filters.heatmapColor}
                          onChange={c => onChange({ ...filters, heatmapColor: c })}
                        />
                      </div>
                    ) : (
                      <>
                        {/* Toggle: uniform / by sport type */}
                        <div className="flex rounded-lg overflow-hidden border border-neutral-200 dark:border-neutral-700 text-xs mb-2">
                          <button
                            onClick={() =>
                              onChange({ ...filters, colorConfig: { ...filters.colorConfig, mode: 'uniform' } })
                            }
                            className={`flex-1 py-1 transition-colors cursor-pointer ${filters.colorConfig.mode === 'uniform' ? 'bg-accent-DEFAULT text-white' : 'text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-700'}`}
                          >
                            {t('map.filters.uniform')}
                          </button>
                          <button
                            onClick={() =>
                              onChange({ ...filters, colorConfig: { ...filters.colorConfig, mode: 'per-type' } })
                            }
                            className={`flex-1 py-1 transition-colors cursor-pointer ${filters.colorConfig.mode === 'per-type' ? 'bg-accent-DEFAULT text-white' : 'text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-700'}`}
                          >
                            {t('map.filters.bySport')}
                          </button>
                        </div>

                        {filters.colorConfig.mode === 'uniform' && (
                          <div className="flex items-center gap-2">
                            <label className="text-xs text-neutral-600 dark:text-neutral-400 flex-1">
                              {t('map.filters.trackColor')}
                            </label>
                            <ColorPicker
                              value={filters.colorConfig.uniformColor}
                              onChange={c =>
                                onChange({ ...filters, colorConfig: { ...filters.colorConfig, uniformColor: c } })
                              }
                            />
                          </div>
                        )}

                        {panelVisible && filters.colorConfig.mode === 'per-type' && statsHint && (
                          <p className="text-xs text-neutral-500 dark:text-neutral-400">{t(statsHint)}</p>
                        )}
                        {panelVisible && filters.colorConfig.mode === 'per-type' && colorTargets.length > 0 && (
                          <div className="space-y-1">
                            {colorTargets.map(({ group: opt, keys, wholeSports, category }) => {
                              const isExpanded = expandedColorGroups.has(opt.value)
                              return (
                                <div key={opt.value}>
                                  <div className="flex items-center gap-1.5">
                                    {groupColorPicker(keys, category, wholeSports)}
                                    <span className="flex-1 text-xs text-neutral-700 dark:text-neutral-300 truncate">
                                      {opt.label}
                                    </span>
                                    {opt.children && (
                                      <button
                                        onClick={() =>
                                          setExpandedColorGroups(prev => {
                                            const next = new Set(prev)
                                            next.has(opt.value) ? next.delete(opt.value) : next.add(opt.value)
                                            return next
                                          })
                                        }
                                        aria-label={
                                          isExpanded
                                            ? t('map.filters.collapseColorGroup', { name: opt.label })
                                            : t('map.filters.expandColorGroup', { name: opt.label })
                                        }
                                        aria-expanded={isExpanded}
                                        className="p-0.5 text-neutral-400 hover:text-neutral-600 cursor-pointer"
                                      >
                                        <svg
                                          className={`w-3 h-3 transition-transform ${isExpanded ? 'rotate-180' : ''}`}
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
                                    )}
                                  </div>
                                  {opt.children && isExpanded && (
                                    <div className="ml-4 mt-1 space-y-1">
                                      {opt.children.map(child => {
                                        const childKey = getOptionKey(child)
                                        return (
                                          <div key={childKey} className="flex items-center gap-1.5">
                                            {colorPicker(childKey)}
                                            <span className="text-xs text-neutral-500 dark:text-neutral-400 truncate">
                                              {child.label}
                                            </span>
                                          </div>
                                        )
                                      })}
                                    </div>
                                  )}
                                </div>
                              )
                            })}
                            <div className="flex gap-2 mt-1">
                              <button
                                onClick={() =>
                                  saveColors(
                                    Object.assign(
                                      {},
                                      ...colorTargets.map(({ keys, category, wholeSports }) =>
                                        groupColorPatch(keys, null, category, wholeSports),
                                      ),
                                    ),
                                  )
                                }
                                className="flex-1 text-xs text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-300 cursor-pointer"
                              >
                                {t('map.filters.reset')}
                              </button>
                            </div>
                          </div>
                        )}
                      </>
                    )}
                  </div>

                  {/* Show locations */}
                  <div className="border-t border-neutral-100 dark:border-neutral-800 pt-3">
                    <label className="flex items-start gap-2 cursor-pointer">
                      <input
                        type="checkbox"
                        checked={filters.showLocationTags ?? true}
                        onChange={e => onChange({ ...filters, showLocationTags: e.target.checked })}
                        className="w-3.5 h-3.5 rounded border-neutral-300 dark:border-neutral-600 text-accent-DEFAULT focus:ring-accent-DEFAULT focus:ring-1 mt-0.5 flex-shrink-0"
                      />
                      <div>
                        <span className="text-sm text-neutral-700 dark:text-neutral-300">
                          {t('map.filters.locationPins')}
                        </span>
                        <p className="text-xs text-neutral-400 dark:text-neutral-500 mt-0.5">
                          {t('map.filters.locationPinsHint')}
                        </p>
                      </div>
                    </label>
                  </div>
                </>
              ) /* End: activity filters */
            }

            {/* Segment configuration */}
            {showSegmentsOverlay &&
              segmentFilters &&
              onSegmentFiltersChange &&
              segmentColors &&
              onSegmentColorsChange && (
                <div className="border-t border-neutral-100 dark:border-neutral-800 pt-3 space-y-2">
                  <span className="text-xs font-semibold text-neutral-500 dark:text-neutral-400 uppercase tracking-wide">
                    {t('map.filters.segments.title')}
                  </span>
                  <div>
                    <div className="text-xs text-neutral-500 dark:text-neutral-400 mb-1">
                      {t('map.filters.segments.type')}:
                    </div>
                    <div className="flex flex-wrap gap-1">
                      {(
                        [
                          { id: 'standard', label: t('map.filters.segments.terrain.standard') },
                          { id: 'trail', label: t('map.filters.segments.terrain.trail') },
                          { id: 'lift', label: t('map.filters.segments.terrain.lift') },
                          { id: 'wintersport', label: t('map.filters.segments.terrain.winter') },
                          { id: 'wassersport', label: t('map.filters.segments.terrain.water') },
                        ] as const
                      ).map(({ id, label }) => (
                        <button
                          key={id}
                          onClick={() =>
                            onSegmentFiltersChange({
                              ...segmentFilters,
                              terrainTypes: segmentFilters.terrainTypes.includes(id)
                                ? segmentFilters.terrainTypes.filter(t => t !== id)
                                : [...segmentFilters.terrainTypes, id],
                            })
                          }
                          className={`px-1.5 py-0.5 text-xs rounded border cursor-pointer transition-colors ${
                            segmentFilters.terrainTypes.includes(id)
                              ? 'bg-accent-DEFAULT text-white border-transparent'
                              : 'border-neutral-300 dark:border-neutral-600 text-neutral-600 dark:text-neutral-300 hover:border-neutral-400'
                          }`}
                        >
                          {label}
                        </button>
                      ))}
                    </div>
                  </div>
                  <div>
                    <div className="text-xs text-neutral-500 dark:text-neutral-400 mb-1">
                      {t('map.filters.segments.courses')}:
                    </div>
                    <div className="flex flex-wrap gap-1">
                      {(
                        [
                          { id: 'line', label: t('map.filters.segments.course.line') },
                          { id: 'checkpoint_sequence', label: t('map.filters.segments.course.checkpointSequence') },
                        ] as const
                      ).map(({ id, label }) => (
                        <button
                          key={id}
                          onClick={() => {
                            const nextCourseKinds = segmentFilters.courseKinds.includes(id)
                              ? segmentFilters.courseKinds.filter(k => k !== id)
                              : [...segmentFilters.courseKinds, id]
                            if (nextCourseKinds.length === 0) return
                            onSegmentFiltersChange({
                              ...segmentFilters,
                              courseKinds: nextCourseKinds,
                            })
                          }}
                          className={`px-1.5 py-0.5 text-xs rounded border cursor-pointer transition-colors ${
                            segmentFilters.courseKinds.includes(id)
                              ? 'bg-accent-DEFAULT text-white border-transparent'
                              : 'border-neutral-300 dark:border-neutral-600 text-neutral-600 dark:text-neutral-300 hover:border-neutral-400'
                          }`}
                        >
                          {label}
                        </button>
                      ))}
                    </div>
                  </div>
                  <label className="flex items-center gap-1.5 text-xs cursor-pointer">
                    <input
                      type="checkbox"
                      checked={segmentFilters.riddenOnly}
                      onChange={e => onSegmentFiltersChange({ ...segmentFilters, riddenOnly: e.target.checked })}
                      className="rounded"
                    />
                    <span>{t('map.filters.segments.riddenOnly')}</span>
                  </label>
                  <label className="flex items-center gap-1.5 text-xs cursor-pointer">
                    <input
                      type="checkbox"
                      checked={segmentFilters.favoritesOnly}
                      onChange={e => onSegmentFiltersChange({ ...segmentFilters, favoritesOnly: e.target.checked })}
                      className="rounded"
                    />
                    <span>{t('map.filters.segments.favoritesOnly')}</span>
                  </label>
                  <div>
                    <div className="text-xs text-neutral-500 dark:text-neutral-400 mb-1">
                      {t('map.filters.segments.sport')}:
                    </div>
                    <div className="flex flex-wrap gap-1">
                      {(
                        [
                          { id: 'bike', label: t('map.filters.segments.sportGroups.bike') },
                          { id: 'foot', label: t('map.filters.segments.sportGroups.foot') },
                          { id: 'ski', label: t('map.filters.segments.sportGroups.ski') },
                          { id: 'paddle', label: t('map.filters.segments.sportGroups.paddle') },
                          { id: 'generic', label: t('map.filters.segments.sportGroups.generic') },
                        ] as const
                      ).map(({ id, label }) => (
                        <button
                          key={id}
                          onClick={() =>
                            onSegmentFiltersChange({
                              ...segmentFilters,
                              sportGroups: segmentFilters.sportGroups.includes(id)
                                ? segmentFilters.sportGroups.filter(g => g !== id)
                                : [...segmentFilters.sportGroups, id],
                            })
                          }
                          className={`px-1.5 py-0.5 text-xs rounded border cursor-pointer transition-colors ${
                            segmentFilters.sportGroups.includes(id)
                              ? 'bg-accent-DEFAULT text-white border-transparent'
                              : 'border-neutral-300 dark:border-neutral-600 text-neutral-600 dark:text-neutral-300 hover:border-neutral-400'
                          }`}
                        >
                          {label}
                        </button>
                      ))}
                    </div>
                  </div>
                  <div>
                    <div className="text-xs text-neutral-500 dark:text-neutral-400 mb-1">
                      {t('map.filters.colors')}:
                    </div>
                    <div className="grid grid-cols-2 gap-x-3 gap-y-1.5">
                      {(
                        [
                          { key: 'standard', label: t('map.filters.segments.color.standard') },
                          { key: 'trail', label: t('map.filters.segments.color.trail') },
                          { key: 'lift', label: t('map.filters.segments.color.lift') },
                          { key: 'wintersport', label: t('map.filters.segments.color.winter') },
                          { key: 'wassersport', label: t('map.filters.segments.color.water') },
                          { key: 'checkpoint', label: t('map.filters.segments.color.checkpoint') },
                          { key: 'ridden', label: t('map.filters.segments.color.ridden') },
                          { key: 'favorite', label: t('map.filters.segments.color.favorite') },
                        ] as { key: keyof SegmentColorConfig; label: string }[]
                      ).map(({ key, label }) => (
                        <div key={key} className="flex items-center gap-1.5 text-xs">
                          <ColorPicker
                            value={segmentColors[key] ?? DEFAULT_SEGMENT_COLORS[key]}
                            onChange={hex => {
                              const next = { ...segmentColors, [key]: hex }
                              onSegmentColorsChange(next)
                              localStorage.setItem('skadia-segment-colors', JSON.stringify(next))
                            }}
                          />
                          <span className="text-neutral-600 dark:text-neutral-300">{label}</span>
                        </div>
                      ))}
                    </div>
                  </div>
                </div>
              )}

            {mouseCoordinates && (
              <div className="flex items-center justify-between gap-2 text-xs text-neutral-700 dark:text-neutral-300">
                <span>{t('map.locationMenu.mouseCoordinates')}</span>
                <Toggle
                  size="sm"
                  checked={mouseCoordinates.enabled}
                  onChange={mouseCoordinates.setEnabled}
                  aria-label={t('map.locationMenu.mouseCoordinates')}
                />
              </div>
            )}

            {/* Reset */}

            {(!allSelected ||
              filters.dateFrom ||
              filters.dateTo ||
              filters.opacity !== defaultMapFilters.opacity ||
              filters.colorConfig.mode !== defaultMapFilters.colorConfig.mode ||
              filters.colorConfig.uniformColor !== defaultMapFilters.colorConfig.uniformColor ||
              filters.showLocationTags !== defaultMapFilters.showLocationTags ||
              filters.heatmapColor !== defaultMapFilters.heatmapColor ||
              (filters.tagFilters?.length ?? 0) > 0 ||
              (filters.gearFilters?.length ?? 0) > 0 ||
              filters.countryCodes.length > 0 ||
              filters.isElectric !== defaultMapFilters.isElectric ||
              filters.isCommute !== defaultMapFilters.isCommute) && (
              <button
                onClick={() => {
                  picker.close()
                  onChange(defaultMapFilters)
                }}
                className="w-full text-xs text-neutral-500 hover:text-neutral-700 dark:hover:text-neutral-300 cursor-pointer"
              >
                {t('map.filters.resetFilters')}
              </button>
            )}
          </div>
        )}
      </div>
    </div>
  )
}

export default memo(MapFilters)
