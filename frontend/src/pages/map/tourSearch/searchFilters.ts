import { useEffect, useLayoutEffect, useMemo, useState } from 'react'
import { flushSync } from 'react-dom'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { fetchGear } from '@/api/gear'
import { fetchTags } from '@/api/tags'
import { heatmapSettingsQuery } from '@/hooks/useHeatmapTiles'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { type MapFilterState, validMapDates } from '@/lib/mapFilterState'
import { modifierLabel } from '@/lib/sportModifiers'
import { generateMapFilterOptions, getOptionKey } from '@/lib/sportOptions'
import type { useActivityLayers } from '../useActivityLayers'

export type SearchSettings = ReturnType<typeof useActivityLayers>['searchSettings']

function missingNames(chips: { id: string; name: string }[], items?: { id: string }[]) {
  if (!items || !chips.length) return []
  const ids = new Set(items.map(item => item.id))
  return chips.filter(chip => !ids.has(chip.id)).map(chip => chip.name)
}

function useSearchVisibility() {
  const [visible, setVisible] = useState(!document.hidden)
  const [attempt, setAttempt] = useState(0)
  const retry = () => setAttempt(n => n + 1)
  useLayoutEffect(() => {
    // Drop both the DOM and the highlight before the tab can resume.
    const hide = () => flushSync(() => setVisible(false))
    const resume = () =>
      flushSync(() => {
        setVisible(!document.hidden)
        retry()
      })
    const change = () => (document.hidden ? hide() : resume())
    const show = (event: PageTransitionEvent) => {
      if (event.persisted) resume()
    }
    document.addEventListener('visibilitychange', change)
    window.addEventListener('pagehide', hide)
    window.addEventListener('pageshow', show)
    return () => {
      document.removeEventListener('visibilitychange', change)
      window.removeEventListener('pagehide', hide)
      window.removeEventListener('pageshow', show)
    }
  }, [])
  return { visible, attempt, retry }
}

// A fresh cache entry can predate a deletion in another tab. Block reads
// synchronously on each new revision and ignore superseded validations.
function useConfirmedSource(
  epoch: string | null,
  queryKey: readonly string[],
  { data, refetch }: { data: unknown; refetch: () => Promise<unknown> },
  enabled = true,
) {
  const client = useQueryClient()
  const [checked, setChecked] = useState<{ epoch: string; previousUpdates: number }>()
  useEffect(() => {
    if (!enabled || !epoch) {
      setChecked(undefined)
      return
    }
    const before = client.getQueryState(queryKey)
    // Refetch replaces a background read, but would join an initial read
    // without data, including one started before this component mounted.
    if (before?.status === 'pending' && before.fetchStatus !== 'idle') {
      void client.cancelQueries({ queryKey, exact: true })
    }
    let current = true
    void refetch().then(() => {
      if (current) setChecked({ epoch, previousUpdates: before?.dataUpdateCount ?? 0 })
    })
    return () => {
      current = false
    }
  }, [client, epoch, queryKey, enabled, refetch])

  if (!enabled) return 'ready'
  const state = client.getQueryState(queryKey)
  if (checked?.epoch !== epoch || state?.fetchStatus !== 'idle') return 'waiting'
  // Cancellation can resolve with the old successful snapshot. A new
  // response increments the counter even when its values are identical.
  if (state.status !== 'success' || state.dataUpdateCount <= checked.previousUpdates) return 'failed'
  // The observer can render after the refetch promise settles.
  return state.data === data ? 'ready' : 'waiting'
}

const tagKey = ['tags']
const gearKey = ['gear']

// Revalidate saved identifiers before letting a missing exclusion broaden a
// returning search. Keep the original chips so they can be removed explicitly.
export function useSearchFilters(filters: MapFilterState, settings: SearchSettings) {
  const { tagFilters, gearFilters } = filters
  const tags = useQuery({
    queryKey: tagKey,
    queryFn: fetchTags,
    enabled: !!tagFilters.length,
    refetchOnMount: false,
  })
  const gear = useQuery({
    queryKey: gearKey,
    queryFn: () => fetchGear(),
    enabled: !!gearFilters.length,
    refetchOnMount: false,
  })
  const { visible, attempt, retry } = useSearchVisibility()
  const epoch = visible ? `${settings.revision}:${attempt}` : null
  const limit = useConfirmedSource(epoch, heatmapSettingsQuery.queryKey, settings)
  const tagList = useConfirmedSource(epoch, tagKey, tags, tags.isEnabled)
  const gearList = useConfirmedSource(epoch, gearKey, gear, gear.isEnabled)
  const sources = [limit, tagList, gearList]
  const checks = [tags, gear].filter(query => query.isEnabled)
  const failed = sources.includes('failed') || settings.failed || checks.some(query => query.isError)
  const pending =
    sources.includes('waiting') || (!failed && (settings.pending || checks.some(query => query.fetchStatus !== 'idle')))

  const { active, invalid } = useFilterSummary(filters)
  invalid.push(...missingNames(tagFilters, tags.data), ...missingNames(gearFilters, gear.data))
  const status = pending ? 'waiting' : failed || invalid.length ? 'invalid' : 'ready'
  return {
    status,
    active: active.join(' · '),
    invalid: invalid.join(', '),
    retry: failed && !pending ? retry : undefined,
  } as const
}

function useFilterSummary(filters: MapFilterState) {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const { tagFilters, gearFilters, sportTypes, dateFrom, dateTo, countryCodes, isElectric, isCommute } = filters
  const sports = useSportSummary(sportTypes)
  const active = [...sports.active]
  const invalid = [...sports.invalid]
  if (dateFrom || dateTo) {
    active.push(t('map.tourSearch.range', { from: dateFrom || '…', to: dateTo || '…' }))
    if (!validMapDates(filters)) invalid.push(t('map.filters.dateRange'))
  }
  const qualifier = (include: boolean, value: string) =>
    t(include ? 'map.tourSearch.only' : 'map.tourSearch.without', { value })
  if (isElectric !== null) active.push(qualifier(isElectric, modifierLabel('is_electric', language)))
  if (isCommute !== null) active.push(qualifier(isCommute, modifierLabel('is_commute', language)))
  active.push(...countryCodes)
  for (const chip of [...tagFilters, ...gearFilters]) {
    active.push(qualifier(chip.state === 'include', chip.name))
  }
  return { active, invalid }
}

function useSportSummary(sportTypes: MapFilterState['sportTypes']) {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  return useMemo(() => {
    const active: string[] = []
    const invalid: string[] = []
    if (sportTypes) {
      const options = generateMapFilterOptions(language).flatMap(group => group.children ?? [group])
      const names = new Map(options.map(option => [getOptionKey(option), option.label]))
      const sports = [...sportTypes].map(key => {
        if (!names.has(key)) invalid.push(key)
        return names.get(key) ?? key
      })
      if (!sports.length) active.push(t('map.tourSearch.noSports'))
      else if (sports.length < names.size || invalid.length) {
        active.push(
          sports.length <= 3 ? sports.join(', ') : t('activityOperations.filters.sportCount', { count: sports.length }),
        )
      }
    }
    return { active, invalid }
  }, [sportTypes, language, t])
}
