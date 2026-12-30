import { useMemo } from 'react'
import type { MapFilterState } from '@/lib/mapFilterState'

// Both readers follow the data filters. Layer appearance and visibility
// must not invalidate an inspection or restart an area search.
export function useActivityFilters(filters: MapFilterState) {
  const { sportTypes, dateFrom, dateTo, tagFilters, gearFilters, countryCodes, isElectric, isCommute } = filters
  return useMemo(
    () => ({ sportTypes, dateFrom, dateTo, tagFilters, gearFilters, countryCodes, isElectric, isCommute }),
    [sportTypes, dateFrom, dateTo, tagFilters, gearFilters, countryCodes, isElectric, isCommute],
  )
}
