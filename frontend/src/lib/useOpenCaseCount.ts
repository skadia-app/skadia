import { useQuery } from '@tanstack/react-query'
import { getFusionCases } from '@/api/importWizard'

/** One count for the activity list and the result of an import. A comparison
 * can finish without a job notification while either view is open. */
export function useOpenCaseCount() {
  return useQuery({
    queryKey: ['recording-groups-badge'],
    queryFn: ({ signal }) => getFusionCases(0, signal, 'debounced'),
    staleTime: 0,
    refetchInterval: query => (query.state.data?.computing ? 10000 : false),
    select: page => page.total,
  })
}
