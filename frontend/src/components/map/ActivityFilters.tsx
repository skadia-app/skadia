import { useState, useEffect, useRef, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import type { MapFilterState } from '@/lib/mapFilterState'
import TagFilterInput from '@/components/TagFilterInput'
import GearFilterInput, { gearTypeIcon } from '@/components/GearFilterInput'
import type { TagFilter } from '@/components/TagFilterInput'
import type { GearFilter, GearFilterState } from '@/components/GearFilterInput'
import { SportFilter } from '@/components/sport/SportFilter'
import { HeatmapApplicableModifierKeys } from '@/lib/generatedHeatmapApplicableModifiers'

const MAP_MODIFIER_KEYS = [...HeatmapApplicableModifierKeys]

function parseCountryCodes(value: string): string[] {
  return [
    ...new Set(
      value
        .split(',')
        .map(v => v.trim().toUpperCase())
        .filter(v => /^[A-Z]{2}$/.test(v)),
    ),
  ]
}

interface Props {
  filters: MapFilterState
  onChange: (filters: MapFilterState) => void
  children?: ReactNode
}

export function ActivityFilters({ filters, onChange, children }: Props) {
  const { t } = useTranslation()
  const countryCodesValue = filters.countryCodes.join(', ')
  const [countryInput, setCountryInput] = useState(countryCodesValue)
  const previousCountryCodesValue = useRef(countryCodesValue)
  useEffect(() => {
    if (previousCountryCodesValue.current !== countryCodesValue) {
      previousCountryCodesValue.current = countryCodesValue
      setCountryInput(countryCodesValue)
    }
  }, [countryCodesValue])

  return (
    <>
      <div className="pt-3">
        <SportFilter
          preset="MAP_PANEL_GPS"
          modifierKeys={MAP_MODIFIER_KEYS}
          value={{
            sportTypes: filters.sportTypes === null ? null : [...filters.sportTypes],
            modifiers: {
              is_electric: filters.isElectric ?? undefined,
              is_commute: filters.isCommute ?? undefined,
            },
          }}
          onChange={next =>
            onChange({
              ...filters,
              sportTypes: next.sportTypes === null ? null : new Set(next.sportTypes),
              isElectric: next.modifiers?.is_electric ?? null,
              isCommute: next.modifiers?.is_commute ?? null,
            })
          }
        />
      </div>
      {children}
      <div>
        <label className="text-xs font-medium text-neutral-500 dark:text-neutral-400 mb-1 block">
          {t('map.filters.countries')}
        </label>
        <input
          aria-label={t('map.filters.countries')}
          value={countryInput}
          onChange={e => {
            const value = e.target.value
            setCountryInput(value)
            onChange({ ...filters, countryCodes: parseCountryCodes(value) })
          }}
          placeholder="CH, IT"
          className="w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 px-2 py-1 text-xs text-neutral-800 dark:text-neutral-200 focus:outline-none focus:ring-1 focus:ring-accent-400"
        />
      </div>
      {/* Tag & Gear filter — combined chips + compact search fields */}
      <div className="space-y-2">
        {/* Combined selected chips (tags + gear) */}
        {((filters.tagFilters?.length ?? 0) > 0 || (filters.gearFilters?.length ?? 0) > 0) && (
          <div>
            <div className="flex flex-wrap gap-1.5 mb-1">
              {(filters.tagFilters ?? [])
                .filter(f => f.state !== undefined)
                .map(chip => (
                  <button
                    key={`tag-${chip.id}`}
                    type="button"
                    onClick={() => {
                      const tags = filters.tagFilters ?? []
                      if (chip.state === 'include') {
                        onChange({
                          ...filters,
                          tagFilters: tags.map(f => (f.id === chip.id ? { ...f, state: 'exclude' as const } : f)),
                        })
                      } else {
                        onChange({ ...filters, tagFilters: tags.filter(f => f.id !== chip.id) })
                      }
                    }}
                    className={[
                      'inline-flex items-center gap-1 px-2 py-0.5 rounded-full text-xs font-medium border transition-all cursor-pointer',
                      chip.state === 'include'
                        ? 'bg-green-100 dark:bg-green-900/40 border-green-400 dark:border-green-600 text-green-800 dark:text-green-200'
                        : 'bg-red-100 dark:bg-red-900/40 border-red-400 dark:border-red-600 text-red-700 dark:text-red-300 line-through',
                    ].join(' ')}
                  >
                    <span className="w-2 h-2 rounded-full flex-shrink-0" style={{ backgroundColor: chip.color }} />
                    {chip.name}
                    <span className="ml-0.5 opacity-60 text-[10px]">{chip.state === 'include' ? '✓' : '✕'}</span>
                  </button>
                ))}
              {(filters.gearFilters ?? [])
                .filter(f => f.state !== undefined)
                .map(chip => (
                  <button
                    key={`gear-${chip.id}`}
                    type="button"
                    onClick={() => {
                      const gear = filters.gearFilters ?? []
                      if (chip.state === 'include') {
                        onChange({
                          ...filters,
                          gearFilters: gear.map(f =>
                            f.id === chip.id ? { ...f, state: 'exclude' as GearFilterState } : f,
                          ),
                        })
                      } else {
                        onChange({ ...filters, gearFilters: gear.filter(f => f.id !== chip.id) })
                      }
                    }}
                    className={[
                      'inline-flex items-center gap-1.5 px-2 py-0.5 rounded-full text-xs font-medium border transition-all cursor-pointer',
                      chip.state === 'include'
                        ? 'bg-green-100 dark:bg-green-900/40 border-green-400 dark:border-green-600 text-green-800 dark:text-green-200'
                        : 'bg-red-100 dark:bg-red-900/40 border-red-400 dark:border-red-600 text-red-700 dark:text-red-300 line-through',
                    ].join(' ')}
                  >
                    <span className="flex-shrink-0" aria-hidden="true">
                      {gearTypeIcon(chip.type)}
                    </span>
                    {chip.name}
                    <span className="ml-0.5 opacity-60 text-[10px]">{chip.state === 'include' ? '✓' : '✕'}</span>
                  </button>
                ))}
            </div>
            <p className="text-[10px] text-neutral-400 dark:text-neutral-500">{t('map.filters.chipCycleHint')}</p>
          </div>
        )}
        <TagFilterInput
          value={filters.tagFilters ?? []}
          onChange={(v: TagFilter[]) => onChange({ ...filters, tagFilters: v })}
          compact
        />
        <GearFilterInput
          value={filters.gearFilters ?? []}
          onChange={(v: GearFilter[]) => onChange({ ...filters, gearFilters: v })}
          compact
        />
      </div>
      {/* Opacity slider */}
      <div>
        <div className="flex items-center justify-between mb-2">
          <span className="text-xs font-medium text-neutral-500 dark:text-neutral-400">{t('map.layers.opacity')}</span>
          <span className="text-xs text-neutral-400 tabular-nums">{filters.opacity}%</span>
        </div>
        <input
          type="range"
          aria-label={t('map.layers.opacity')}
          min={0}
          max={100}
          value={filters.opacity}
          onChange={e => onChange({ ...filters, opacity: Number(e.target.value) })}
          className="w-full h-1.5 rounded-full appearance-none bg-neutral-200 dark:bg-neutral-700 accent-accent-DEFAULT cursor-pointer"
        />
      </div>
    </>
  )
}
