import { useEffect, useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { fetchGear } from '@/api/gear'
import { fetchDevices } from '@/api/hardware'
import { fetchTags } from '@/api/tags'
import { useClickOutside } from '@/hooks/useClickOutside'
import { generateActivityFilterOptions, getAllSportKeys } from '@/lib/sportOptions'
import { sportLabel } from '@/lib/sportTaxonomy'
import { Pill } from '@/components/ui/Pill'
import { SportFilter } from '@/components/sport/SportFilter'
import TagFilterInput from '@/components/TagFilterInput'
import GearFilterInput, { gearTypeIcon } from '@/components/GearFilterInput'
import { modifierKeysForCapability, modifierLabel } from '@/lib/sportModifiers'
import type { TagFilter, TagFilterState } from '@/components/TagFilterInput'
import type { GearFilter, GearFilterState, DeviceFilter } from '@/components/GearFilterInput'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { hardwareDeviceOption } from '@/lib/deviceUtils'
import { displayTagName } from '@/lib/i18nDisplay'
import { canonicalUuid, UUID_PATTERN } from '@/lib/uuid'

const ACTIVITY_SPORT_OPTIONS = generateActivityFilterOptions()
const ALL_SPORT_KEYS = getAllSportKeys(ACTIVITY_SPORT_OPTIONS)
const ACTIVITY_MODIFIER_KEYS = modifierKeysForCapability('modifier_filter')

export interface ActivityFilterState {
  sportTypes: Set<string> | null
  dateFrom: string
  dateTo: string
  isIndoor: boolean | null
  hasGPS: boolean | null
  isElectric: boolean | null
  isVirtual: boolean | null
  isCommute: boolean | null
  liftReviewPending: boolean
  valueReviewOpen: boolean
  gearId: string
  tagFilters: TagFilter[]
  gearFilters: GearFilter[]
  deviceFilters: DeviceFilter[]
  countryCodes: string[]
  search: string
}

export const EMPTY_FILTERS: ActivityFilterState = {
  sportTypes: null,
  dateFrom: '',
  dateTo: '',
  isIndoor: null,
  hasGPS: null,
  isElectric: null,
  isVirtual: null,
  isCommute: null,
  liftReviewPending: false,
  valueReviewOpen: false,
  gearId: '',
  tagFilters: [],
  gearFilters: [],
  deviceFilters: [],
  countryCodes: [],
  search: '',
}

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

/** The ids in the parameters include_<kind> and exclude_<kind>, each once. The API rejects other text than ids. */
function parseIdFilters(p: URLSearchParams, kind: string): { id: string; state: 'include' | 'exclude' }[] {
  const states = new Map<string, 'include' | 'exclude'>()
  for (const state of ['include', 'exclude'] as const) {
    for (const text of p.get(`${state}_${kind}`)?.split(',') ?? []) {
      const id = canonicalUuid(text)
      if (UUID_PATTERN.test(id) && !states.has(id)) states.set(id, state)
    }
  }
  return [...states].map(([id, state]) => ({ id, state }))
}

/**
 * Adds names, colours and types to filters restored from the URL, which holds
 * ids only. The filters work without them, so the lists are read for display
 * alone. An id that is in none of them, such as that of a deleted tag, stays a
 * filter that can be removed.
 */
function useNamedFilters(filters: ActivityFilterState) {
  const { t } = useTranslation()
  const unnamed = (list: { name: string }[]) => list.some(f => f.name === '')
  const tags = useQuery({ queryKey: ['tags'], queryFn: fetchTags, enabled: unnamed(filters.tagFilters) })
  const gear = useQuery({ queryKey: ['gear'], queryFn: () => fetchGear(), enabled: unnamed(filters.gearFilters) })
  const devices = useQuery({
    queryKey: ['devices-all'],
    queryFn: () => fetchDevices(),
    enabled: unnamed(filters.deviceFilters),
  })
  // Only a list that was just loaded shows that an entry does not exist.
  const missing = (query: { isSuccess: boolean; isFetching: boolean }, unknown: string) =>
    query.isSuccess && !query.isFetching ? unknown : '…'

  return {
    tagFilters: filters.tagFilters.map(f => {
      if (f.name) return f
      const tag = tags.data?.find(item => item.id === f.id)
      return {
        ...f,
        name: tag ? displayTagName(tag, t) : missing(tags, t('activityOperations.filters.unknownTag')),
        color: tag?.color ?? '#9ca3af',
      }
    }),
    gearFilters: filters.gearFilters.map(f => {
      if (f.name) return f
      const item = gear.data?.find(entry => entry.id === f.id)
      return {
        ...f,
        name: item?.name ?? missing(gear, t('activityOperations.filters.unknownGear')),
        type: item?.type ?? '',
      }
    }),
    deviceFilters: filters.deviceFilters.map(f => {
      if (f.name) return f
      const device = devices.data?.find(item => item.id === f.id)
      return {
        ...f,
        name: device ? hardwareDeviceOption(device, t) : missing(devices, t('devicePages.unknownDevice')),
        deviceType: device?.type ?? f.deviceType,
      }
    }),
  }
}

/** Serialize filter state to URL search params */
export function filtersToParams(f: ActivityFilterState): URLSearchParams {
  const p = new URLSearchParams()
  if (f.sportTypes !== null && f.sportTypes.size > 0 && f.sportTypes.size < ALL_SPORT_KEYS.length) {
    p.set('sports', [...f.sportTypes].join(','))
  }
  if (f.dateFrom) p.set('from', f.dateFrom)
  if (f.dateTo) p.set('to', f.dateTo)
  if (f.isIndoor !== null) p.set('indoor', String(f.isIndoor))
  if (f.hasGPS !== null) p.set('gps', String(f.hasGPS))
  if (f.isElectric !== null) p.set('ebike', String(f.isElectric))
  if (f.isVirtual !== null) p.set('virtual', String(f.isVirtual))
  if (f.isCommute !== null) p.set('commute', String(f.isCommute))
  if (f.liftReviewPending) p.set('lift_review', 'pending')
  if (f.valueReviewOpen) p.set('value_review', 'open')
  if (f.gearId) p.set('gear', f.gearId)
  if (f.search) p.set('q', f.search)
  const includeTags = f.tagFilters.filter(tf => tf.state === 'include').map(tf => tf.id)
  const excludeTags = f.tagFilters.filter(tf => tf.state === 'exclude').map(tf => tf.id)
  const includeGear = f.gearFilters.filter(gf => gf.state === 'include').map(gf => gf.id)
  const excludeGear = f.gearFilters.filter(gf => gf.state === 'exclude').map(gf => gf.id)
  if (includeTags.length) p.set('include_tags', includeTags.join(','))
  if (excludeTags.length) p.set('exclude_tags', excludeTags.join(','))
  if (includeGear.length) p.set('include_gear', includeGear.join(','))
  if (excludeGear.length) p.set('exclude_gear', excludeGear.join(','))
  const includeDevices = f.deviceFilters.filter(df => df.state === 'include').map(df => df.id)
  const excludeDevices = f.deviceFilters.filter(df => df.state === 'exclude').map(df => df.id)
  if (includeDevices.length) p.set('include_devices', includeDevices.join(','))
  if (excludeDevices.length) p.set('exclude_devices', excludeDevices.join(','))
  if (f.countryCodes.length) p.set('countries', f.countryCodes.join(','))
  return p
}

/** Deserialize URL search params to filter state */
export function paramsToFilters(p: URLSearchParams): ActivityFilterState {
  const f: ActivityFilterState = { ...EMPTY_FILTERS }
  const sports = p.get('sports')
  if (sports) f.sportTypes = new Set(sports.split(','))
  f.dateFrom = p.get('from') ?? ''
  f.dateTo = p.get('to') ?? ''
  const indoor = p.get('indoor')
  if (indoor !== null) f.isIndoor = indoor === 'true'
  const gps = p.get('gps')
  if (gps !== null) f.hasGPS = gps === 'true'
  const ebike = p.get('ebike')
  if (ebike !== null) f.isElectric = ebike === 'true'
  const virtual_ = p.get('virtual')
  if (virtual_ !== null) f.isVirtual = virtual_ === 'true'
  const commute = p.get('commute')
  if (commute !== null) f.isCommute = commute === 'true'
  f.liftReviewPending = p.get('lift_review') === 'pending'
  f.valueReviewOpen = p.get('value_review') === 'open'
  f.gearId = p.get('gear') ?? ''
  f.search = p.get('q') ?? ''
  f.countryCodes = parseCountryCodes(p.get('countries') ?? '')
  // The URL has ids only. useNamedFilters looks up what the chips show.
  f.tagFilters = parseIdFilters(p, 'tags').map(item => ({ ...item, name: '', color: '' }))
  f.gearFilters = parseIdFilters(p, 'gear').map(item => ({ ...item, name: '', type: '' }))
  f.deviceFilters = parseIdFilters(p, 'devices').map(item => ({ ...item, name: '', deviceType: 'recorder' }))
  return f
}

/** Convert ActivityFilterState to API query params */
export function filtersToApiParams(f: ActivityFilterState) {
  const includeTags = f.tagFilters.filter(tf => tf.state === 'include').map(tf => tf.id)
  const excludeTags = f.tagFilters.filter(tf => tf.state === 'exclude').map(tf => tf.id)
  const includeGear = f.gearFilters.filter(gf => gf.state === 'include').map(gf => gf.id)
  const excludeGear = f.gearFilters.filter(gf => gf.state === 'exclude').map(gf => gf.id)
  const includeDevices = f.deviceFilters.filter(df => df.state === 'include').map(df => df.id)
  const excludeDevices = f.deviceFilters.filter(df => df.state === 'exclude').map(df => df.id)
  const base = {
    dateFrom: f.dateFrom,
    dateTo: f.dateTo,
    isIndoor: f.isIndoor,
    hasGPS: f.hasGPS,
    isElectric: f.isElectric,
    isVirtual: f.isVirtual,
    isCommute: f.isCommute,
    liftReview: f.liftReviewPending ? ('pending' as const) : undefined,
    valueReview: f.valueReviewOpen ? ('open' as const) : undefined,
    gearId: f.gearId,
    search: f.search,
    includeTags: includeTags.length ? includeTags : undefined,
    excludeTags: excludeTags.length ? excludeTags : undefined,
    includeGear: includeGear.length ? includeGear : undefined,
    excludeGear: excludeGear.length ? excludeGear : undefined,
    includeDevices: includeDevices.length ? includeDevices : undefined,
    excludeDevices: excludeDevices.length ? excludeDevices : undefined,
    countryCodes: f.countryCodes.length ? f.countryCodes : undefined,
  }
  if (f.sportTypes === null || f.sportTypes.size === ALL_SPORT_KEYS.length) {
    return { sportTypes: undefined, ...base }
  }
  return { sportTypes: [...f.sportTypes], ...base }
}

interface Props {
  filters: ActivityFilterState
  onChange: (filters: ActivityFilterState) => void
}

export default function ActivityFilters({ filters, onChange }: Props) {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const [open, setOpen] = useState(false)
  const countryCodesValue = filters.countryCodes.join(', ')
  const [countryInput, setCountryInput] = useState(countryCodesValue)
  const previousCountryCodesValue = useRef(countryCodesValue)
  const popoverRef = useRef<HTMLDivElement>(null)

  // Close popover on outside click
  useClickOutside(popoverRef, () => setOpen(false), open)

  useEffect(() => {
    if (previousCountryCodesValue.current !== countryCodesValue) {
      previousCountryCodesValue.current = countryCodesValue
      setCountryInput(countryCodesValue)
    }
  }, [countryCodesValue])

  const named = useNamedFilters(filters)

  // Count active filters
  const activeCount = countActive(filters)

  function countActive(f: ActivityFilterState): number {
    let n = 0
    if (f.sportTypes !== null && !ALL_SPORT_KEYS.every(k => f.sportTypes!.has(k))) n++
    if (f.dateFrom) n++
    if (f.dateTo) n++
    if (f.isIndoor !== null) n++
    if (f.hasGPS !== null) n++
    if (f.isElectric !== null) n++
    if (f.isVirtual !== null) n++
    if (f.isCommute !== null) n++
    if (f.liftReviewPending) n++
    if (f.valueReviewOpen) n++
    if (f.gearId) n++
    if (f.tagFilters.length) n++
    if (f.gearFilters.length) n++
    if (f.deviceFilters.length) n++
    if (f.countryCodes.length) n++
    return n
  }

  function resetFilters() {
    onChange({ ...EMPTY_FILTERS, search: filters.search })
  }

  // Active filter chips
  const chips: { label: string; onRemove: () => void }[] = []

  if (filters.sportTypes !== null && filters.sportTypes.size < ALL_SPORT_KEYS.length) {
    const labels = [...filters.sportTypes].map(k => {
      const [sport, sub] = k.split(':')
      return sportLabel(sport, sub || undefined, { language })
    })
    const display =
      labels.length <= 3 ? labels.join(', ') : t('activityOperations.filters.sportCount', { count: labels.length })
    chips.push({ label: display, onRemove: () => onChange({ ...filters, sportTypes: null }) })
  }
  if (filters.dateFrom) {
    chips.push({
      label: t('activityOperations.filters.fromDate', { date: filters.dateFrom }),
      onRemove: () => onChange({ ...filters, dateFrom: '' }),
    })
  }
  if (filters.dateTo) {
    chips.push({
      label: t('activityOperations.filters.toDate', { date: filters.dateTo }),
      onRemove: () => onChange({ ...filters, dateTo: '' }),
    })
  }
  if (filters.hasGPS !== null) {
    chips.push({
      label: filters.hasGPS ? t('activityOperations.filters.withGps') : t('activityOperations.filters.withoutGps'),
      onRemove: () => onChange({ ...filters, hasGPS: null }),
    })
  }
  if (filters.isIndoor !== null) {
    chips.push({
      label: filters.isIndoor
        ? t('activityOperations.filters.onlyModifier', { modifier: modifierLabel('is_indoor', language) })
        : t('activityOperations.filters.withoutModifier', { modifier: modifierLabel('is_indoor', language) }),
      onRemove: () => onChange({ ...filters, isIndoor: null }),
    })
  }
  if (filters.isElectric !== null) {
    chips.push({
      label: filters.isElectric
        ? t('activityOperations.filters.onlyModifier', { modifier: modifierLabel('is_electric', language) })
        : t('activityOperations.filters.withoutModifier', { modifier: modifierLabel('is_electric', language) }),
      onRemove: () => onChange({ ...filters, isElectric: null }),
    })
  }
  if (filters.isVirtual !== null) {
    chips.push({
      label: filters.isVirtual
        ? t('activityOperations.filters.onlyModifier', { modifier: modifierLabel('is_virtual', language) })
        : t('activityOperations.filters.withoutModifier', { modifier: modifierLabel('is_virtual', language) }),
      onRemove: () => onChange({ ...filters, isVirtual: null }),
    })
  }
  if (filters.isCommute !== null) {
    chips.push({
      label: filters.isCommute
        ? t('activityOperations.filters.onlyModifier', { modifier: modifierLabel('is_commute', language) })
        : t('activityOperations.filters.withoutModifier', { modifier: modifierLabel('is_commute', language) }),
      onRemove: () => onChange({ ...filters, isCommute: null }),
    })
  }
  if (filters.liftReviewPending) {
    chips.push({
      label: t('activityOperations.filters.liftReviewPending'),
      onRemove: () => onChange({ ...filters, liftReviewPending: false }),
    })
  }
  if (filters.valueReviewOpen) {
    chips.push({
      label: t('activityOperations.filters.valueReviewOpen'),
      onRemove: () => onChange({ ...filters, valueReviewOpen: false }),
    })
  }
  if (filters.gearId) {
    chips.push({ label: t('activityOperations.gear.title'), onRemove: () => onChange({ ...filters, gearId: '' }) })
  }
  if (filters.countryCodes.length) {
    chips.push({
      label:
        filters.countryCodes.length <= 3
          ? filters.countryCodes.join(', ')
          : t('activityOperations.filters.countryCount', { count: filters.countryCodes.length }),
      onRemove: () => onChange({ ...filters, countryCodes: [] }),
    })
  }
  // Tag and gear chips are rendered separately with tri-state cycling

  return (
    <div className="sm:relative" ref={popoverRef}>
      {/* Trigger button */}
      <button
        onClick={() => setOpen(!open)}
        className={`inline-flex items-center gap-1.5 px-3 py-1.5 text-xs rounded-lg border transition-colors cursor-pointer ${
          activeCount > 0
            ? 'border-accent-400 bg-orange-50 dark:bg-orange-950/30 text-accent-600 dark:text-orange-400'
            : 'border-neutral-200 dark:border-neutral-700 text-neutral-600 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800'
        }`}
      >
        <svg className="w-3.5 h-3.5" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2}>
          <path
            strokeLinecap="round"
            strokeLinejoin="round"
            d="M3 4a1 1 0 011-1h16a1 1 0 011 1v2.586a1 1 0 01-.293.707l-6.414 6.414a1 1 0 00-.293.707V17l-4 4v-6.586a1 1 0 00-.293-.707L3.293 7.293A1 1 0 013 6.586V4z"
          />
        </svg>
        {t('activityOperations.filters.trigger')}
        {activeCount > 0 && (
          <span className="inline-flex items-center justify-center w-4 h-4 text-[10px] font-bold rounded-full bg-accent-DEFAULT text-white">
            {activeCount}
          </span>
        )}
      </button>

      {/* Popover. The button can be anywhere in its row on a phone, where the panel
          opens below it but keeps to the edges of the nearest positioned parent. */}
      {open && (
        <div
          onMouseDown={e => e.stopPropagation()}
          className="absolute max-sm:inset-x-0 max-sm:max-w-80 sm:right-0 sm:top-full sm:w-80 mt-1 z-20 bg-white dark:bg-neutral-900 rounded-xl shadow-lg border border-neutral-200 dark:border-neutral-800"
          style={{ maxHeight: 'calc(100vh - 80px)' }}
        >
          <div className="overflow-y-auto p-4 space-y-4" style={{ maxHeight: 'calc(100vh - 82px)' }}>
            <SportFilter
              preset="ACTIVITY_ALL"
              modifierKeys={ACTIVITY_MODIFIER_KEYS}
              value={{
                sportTypes: filters.sportTypes === null ? null : [...filters.sportTypes],
                modifiers: {
                  is_electric: filters.isElectric ?? undefined,
                  is_indoor: filters.isIndoor ?? undefined,
                  is_virtual: filters.isVirtual ?? undefined,
                  is_commute: filters.isCommute ?? undefined,
                },
              }}
              onChange={next =>
                onChange({
                  ...filters,
                  sportTypes: next.sportTypes === null ? null : new Set(next.sportTypes),
                  isElectric: next.modifiers?.is_electric ?? null,
                  isIndoor: next.modifiers?.is_indoor ?? null,
                  isVirtual: next.modifiers?.is_virtual ?? null,
                  isCommute: next.modifiers?.is_commute ?? null,
                })
              }
            />

            {/* Zeitraum */}
            <div>
              <div className="text-xs font-medium text-neutral-500 dark:text-neutral-400 mb-2">
                {t('activityOperations.filters.period')}
              </div>
              <div className="grid grid-cols-2 gap-2">
                <div>
                  <label className="text-[10px] text-neutral-400 mb-0.5 block">
                    {t('activityOperations.filters.from')}
                  </label>
                  <input
                    type="date"
                    value={filters.dateFrom}
                    onChange={e => onChange({ ...filters, dateFrom: e.target.value })}
                    className="w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-sm px-2.5 py-1.5 text-neutral-800 dark:text-neutral-200 focus:outline-none focus:ring-1 focus:ring-accent-400"
                  />
                </div>
                <div>
                  <label className="text-[10px] text-neutral-400 mb-0.5 block">
                    {t('activityOperations.filters.to')}
                  </label>
                  <input
                    type="date"
                    value={filters.dateTo}
                    onChange={e => onChange({ ...filters, dateTo: e.target.value })}
                    className="w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-sm px-2.5 py-1.5 text-neutral-800 dark:text-neutral-200 focus:outline-none focus:ring-1 focus:ring-accent-400"
                  />
                </div>
              </div>
            </div>

            <div>
              <label className="text-xs font-medium text-neutral-500 dark:text-neutral-400 mb-2 block">
                {t('activityOperations.filters.countries')}
              </label>
              <input
                value={countryInput}
                onChange={e => {
                  const value = e.target.value
                  setCountryInput(value)
                  onChange({ ...filters, countryCodes: parseCountryCodes(value) })
                }}
                placeholder="CH, IT"
                className="w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-sm px-2.5 py-1.5 text-neutral-800 dark:text-neutral-200 focus:outline-none focus:ring-1 focus:ring-accent-400"
              />
            </div>

            {/* GPS */}
            <div>
              <div>
                <div className="text-xs font-medium text-neutral-500 dark:text-neutral-400 mb-2">
                  {t('automationRules.summary.fields.has_gps')}
                </div>
                <div className="flex rounded-lg overflow-hidden border border-neutral-200 dark:border-neutral-700 text-xs">
                  {(
                    [
                      [null, t('common.all')],
                      [true, t('common.yes')],
                      [false, t('common.no')],
                    ] as [boolean | null, string][]
                  ).map(([val, label]) => (
                    <button
                      key={String(val)}
                      onClick={() => onChange({ ...filters, hasGPS: val })}
                      className={`flex-1 px-2 py-1.5 transition-colors cursor-pointer ${
                        filters.hasGPS === val
                          ? 'bg-accent-DEFAULT text-white font-medium'
                          : 'text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800'
                      }`}
                    >
                      {label}
                    </button>
                  ))}
                </div>
              </div>
            </div>

            {/* Liftprüfung */}
            <div>
              <label className="flex items-center gap-2 text-xs text-neutral-700 dark:text-neutral-300 cursor-pointer">
                <input
                  type="checkbox"
                  checked={filters.liftReviewPending}
                  onChange={e => onChange({ ...filters, liftReviewPending: e.target.checked })}
                  className="rounded border-neutral-300 accent-accent-DEFAULT focus:ring-accent-DEFAULT"
                />
                {t('activityOperations.filters.liftReviewPending')}
              </label>
            </div>

            {/* Value review */}
            <div>
              <label className="flex items-center gap-2 text-xs text-neutral-700 dark:text-neutral-300 cursor-pointer">
                <input
                  type="checkbox"
                  checked={filters.valueReviewOpen}
                  onChange={e => onChange({ ...filters, valueReviewOpen: e.target.checked })}
                  className="rounded border-neutral-300 accent-accent-DEFAULT focus:ring-accent-DEFAULT"
                />
                {t('activityOperations.filters.valueReviewOpen')}
              </label>
            </div>

            {/* Tags (tri-state filter) */}
            <div>
              <TagFilterInput
                value={filters.tagFilters}
                onChange={(v: TagFilter[]) => onChange({ ...filters, tagFilters: v })}
              />
            </div>

            {/* Gear & Device (tri-state filter) */}
            <div>
              <GearFilterInput
                value={filters.gearFilters}
                onChange={(v: GearFilter[]) => onChange({ ...filters, gearFilters: v })}
                deviceValue={filters.deviceFilters}
                onDeviceChange={(v: DeviceFilter[]) => onChange({ ...filters, deviceFilters: v })}
              />
            </div>

            {/* Reset */}
            {activeCount > 0 && (
              <button
                onClick={resetFilters}
                className="w-full text-xs text-neutral-500 hover:text-neutral-700 dark:hover:text-neutral-300 cursor-pointer py-1"
              >
                {t('activityOperations.filters.reset')}
              </button>
            )}
          </div>
        </div>
      )}

      {/* Active filter chips (rendered inline below button) */}
      {(chips.length > 0 ||
        filters.tagFilters.length > 0 ||
        filters.gearFilters.length > 0 ||
        filters.deviceFilters.length > 0) && (
        <div className="flex flex-wrap gap-1.5 mt-2">
          {chips.map(chip => (
            <Pill
              key={chip.label}
              size="sm"
              active={true}
              onClick={chip.onRemove}
              ariaLabel={t('activityOperations.filters.removeFilter', { label: chip.label })}
            >
              {chip.label}
              <span className="ml-1 opacity-60 text-xs">&times;</span>
            </Pill>
          ))}
          {named.tagFilters.map(tf => (
            <button
              key={`tag-${tf.id}`}
              onClick={() => {
                if (tf.state === 'include') {
                  onChange({
                    ...filters,
                    tagFilters: filters.tagFilters.map(f =>
                      f.id === tf.id ? { ...f, state: 'exclude' as TagFilterState } : f,
                    ),
                  })
                } else {
                  onChange({ ...filters, tagFilters: filters.tagFilters.filter(f => f.id !== tf.id) })
                }
              }}
              className={`inline-flex items-center gap-1 px-2 py-0.5 text-[11px] rounded-full border cursor-pointer transition-colors ${
                tf.state === 'include'
                  ? 'bg-green-100 dark:bg-green-900/40 border-green-400 dark:border-green-600 text-green-800 dark:text-green-200'
                  : 'bg-red-100 dark:bg-red-900/40 border-red-400 dark:border-red-600 text-red-700 dark:text-red-300 line-through'
              }`}
            >
              <span className="w-2 h-2 rounded-full flex-shrink-0" style={{ backgroundColor: tf.color }} />
              {tf.name}
              <span className="opacity-60 text-[10px]">{tf.state === 'include' ? '\u2713' : '\u2715'}</span>
            </button>
          ))}
          {named.gearFilters.map(gf => (
            <button
              key={`gear-${gf.id}`}
              onClick={() => {
                if (gf.state === 'include') {
                  onChange({
                    ...filters,
                    gearFilters: filters.gearFilters.map(f =>
                      f.id === gf.id ? { ...f, state: 'exclude' as GearFilterState } : f,
                    ),
                  })
                } else {
                  onChange({ ...filters, gearFilters: filters.gearFilters.filter(f => f.id !== gf.id) })
                }
              }}
              className={`inline-flex items-center gap-1.5 px-2 py-0.5 text-[11px] rounded-full border cursor-pointer transition-colors ${
                gf.state === 'include'
                  ? 'bg-green-100 dark:bg-green-900/40 border-green-400 dark:border-green-600 text-green-800 dark:text-green-200'
                  : 'bg-red-100 dark:bg-red-900/40 border-red-400 dark:border-red-600 text-red-700 dark:text-red-300 line-through'
              }`}
            >
              <span className="flex-shrink-0">{gearTypeIcon(gf.type)}</span>
              {gf.name}
              <span className="opacity-60 text-[10px]">{gf.state === 'include' ? '\u2713' : '\u2715'}</span>
            </button>
          ))}
          {named.deviceFilters.map(df => (
            <button
              key={`device-${df.id}`}
              onClick={() => {
                if (df.state === 'include') {
                  onChange({
                    ...filters,
                    deviceFilters: filters.deviceFilters.map(f =>
                      f.id === df.id ? { ...f, state: 'exclude' as GearFilterState } : f,
                    ),
                  })
                } else {
                  onChange({ ...filters, deviceFilters: filters.deviceFilters.filter(f => f.id !== df.id) })
                }
              }}
              className={`inline-flex items-center gap-1.5 px-2 py-0.5 text-[11px] rounded-full border cursor-pointer transition-colors ${
                df.state === 'include'
                  ? 'bg-green-100 dark:bg-green-900/40 border-green-400 dark:border-green-600 text-green-800 dark:text-green-200'
                  : 'bg-red-100 dark:bg-red-900/40 border-red-400 dark:border-red-600 text-red-700 dark:text-red-300 line-through'
              }`}
            >
              <span className="flex-shrink-0">{df.deviceType === 'recorder' ? '📡' : '📶'}</span>
              {df.name}
              <span className="opacity-60 text-[10px]">{df.state === 'include' ? '\u2713' : '\u2715'}</span>
            </button>
          ))}
        </div>
      )}
    </div>
  )
}
