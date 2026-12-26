import { useQuery } from '@tanstack/react-query'
import { useMemo } from 'react'
import { SPORT_TYPE_STATS_KEY } from '@/lib/queryKeys'
import { fetchSportTypeStats, type SportTypeStatItem, type SportTypeStatsRange } from '@/api/stats'
import { filterToExistingSports, getOptionKey, type SportOption } from '@/lib/sportOptions'

export function useSportTypeStats(enabled: boolean, range?: SportTypeStatsRange) {
  return useQuery({
    queryKey: [...SPORT_TYPE_STATS_KEY, ...(range?.from || range?.to ? [range] : [])],
    queryFn: () => fetchSportTypeStats(range),
    enabled,
  })
}

export function filterBySportStats(options: SportOption[], stats: SportTypeStatItem[] | null) {
  if (!stats) return options
  const keys = new Set(stats.map(s => getOptionKey({ value: s.sport_type, subType: s.sub_type ?? undefined })))
  return filterToExistingSports(options, keys)
}

export function useVisibleSportOptions(
  options: SportOption[],
  hideUnused: boolean,
  { range }: { range?: SportTypeStatsRange } = {},
) {
  const { data } = useSportTypeStats(hideUnused, range)
  // Ordinary filters remain usable even when no statistics are available.
  return useMemo(
    () => filterBySportStats(options, hideUnused && data?.length ? data : null),
    [data, options, hideUnused],
  )
}
