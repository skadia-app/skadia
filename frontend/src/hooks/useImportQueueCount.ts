import { useQuery } from '@tanstack/react-query'
import { fetchImportQueueCount } from '@/api/importQueue'

/** The number of imports that wait for a decision. */
export function useImportQueueCount() {
  return useQuery({
    queryKey: ['import-queue-count'],
    queryFn: fetchImportQueueCount,
    staleTime: 30_000,
    retry: false,
  })
}
