import { useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import { fetchSummitCollection, type SummitVisit } from '@/api/summits'
import type { ElevClass } from '@/components/summit/summitConstants'
import { useCurrentUserId } from '@/providers/UserProvider'

// Shared empty list while loading, so the returned arrays keep their identity
// across renders and memos/effects of consumers do not rerun.
const NO_SUMMITS: SummitVisit[] = []

interface UseSummitCollectionOptions {
  countryFilter: string
  elevClass: ElevClass
  yearFilter: string
}

/** Every summit and pass the user has visited. */
export function useAllSummits(enabled = true) {
  // user_id in the query key — visited summits are user-private; prevents
  // cross-user cache hits if logout clear() ever fails.
  const userId = useCurrentUserId()
  return useQuery({
    queryKey: ['summit-collection-all', userId],
    queryFn: () => fetchSummitCollection(),
    staleTime: 5 * 60 * 1000,
    enabled,
  })
}

export function useSummitCollection({ countryFilter, elevClass, yearFilter }: UseSummitCollectionOptions) {
  const userId = useCurrentUserId()
  const { data: allSummits, isLoading: isLoadingAll } = useAllSummits()

  const isFiltered = !!(countryFilter || elevClass.min != null || elevClass.max != null || yearFilter)

  const { data: filteredData, isLoading: isLoadingFiltered } = useQuery({
    queryKey: ['summit-collection', userId, countryFilter, elevClass.id, yearFilter],
    queryFn: () =>
      fetchSummitCollection({
        country: countryFilter || undefined,
        min_elevation: elevClass.min ?? undefined,
        max_elevation: elevClass.max ?? undefined,
        year: yearFilter ? Number(yearFilter) : undefined,
      }),
    enabled: isFiltered,
    staleTime: 2 * 60 * 1000,
  })

  const displaySummits = (isFiltered ? filteredData : allSummits) ?? NO_SUMMITS
  const isLoading = isLoadingAll || (isFiltered && isLoadingFiltered)

  const availableCountries = useMemo(
    () => [...new Set((allSummits ?? []).flatMap(s => s.country_codes ?? []).filter(Boolean))].sort(),
    [allSummits],
  )

  const availableYears = useMemo(() => {
    const years = new Set<string>()
    for (const s of allSummits ?? []) {
      if (s.first_visit) years.add(new Date(s.first_visit).getFullYear().toString())
      if (s.last_visit) years.add(new Date(s.last_visit).getFullYear().toString())
    }
    return [...years].sort().reverse()
  }, [allSummits])

  return {
    allSummits: allSummits ?? NO_SUMMITS,
    displaySummits,
    isLoading,
    isFiltered,
    availableCountries,
    availableYears,
  }
}
