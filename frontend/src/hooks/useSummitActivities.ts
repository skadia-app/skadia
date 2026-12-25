import { useQuery } from '@tanstack/react-query'
import { fetchSummitActivities, type SummitVisit } from '@/api/summits'

/** The visits of a summit, or only those of a year. */
export function useSummitActivities(summit: SummitVisit, year?: number) {
  return useQuery({
    queryKey: ['summit-activities', summit.osm_type, summit.osm_id, summit.category, summit.name, year],
    queryFn: () => fetchSummitActivities(summit, year),
    staleTime: 5 * 60 * 1000,
  })
}
