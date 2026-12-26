import { useQuery } from '@tanstack/react-query'
import { useMemo } from 'react'
import { fetchSportTypeStats, type SportTypeStatsRange } from '@/api/stats'
import { filterToExistingSports, getOptionKey, type SportOption } from '@/lib/sportOptions'

export function useSportTypeStats(enabled: boolean, range?: SportTypeStatsRange) {
  return useQuery({
    queryKey: ['sport-type-stats', ...(range?.from || range?.to ? [range] : [])],
    queryFn: () => fetchSportTypeStats(range),
    enabled,
  })
}

export function useVisibleSportOptions(
  options: SportOption[],
  hideUnused: boolean,
  { range, empty = 'show-all' }: { range?: SportTypeStatsRange; empty?: 'show-all' | 'show-none' } = {},
) {
  const { data } = useSportTypeStats(hideUnused, range)
  return useMemo(() => {
    // Filters remain usable with no history, but a group edit must not target hidden sports.
    if (!hideUnused || !data || (!data.length && empty === 'show-all')) return options
    const keys = new Set(data.map(s => getOptionKey({ value: s.sport_type, subType: s.sub_type ?? undefined })))
    return filterToExistingSports(options, keys)
  }, [data, options, hideUnused, empty])
}
