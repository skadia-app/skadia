import type { QueryClient } from '@tanstack/react-query'

export function invalidateTagLifecycleQueries(queryClient: QueryClient) {
  queryClient.invalidateQueries({ queryKey: ['tags'] })
  queryClient.invalidateQueries({ queryKey: ['tag-activities'] })
  queryClient.invalidateQueries({ queryKey: ['tag-delete-impact'] })
  queryClient.invalidateQueries({ queryKey: ['tag-merge-preview'] })
  queryClient.invalidateQueries({ queryKey: ['activities'] })
  queryClient.invalidateQueries({ queryKey: ['activities-infinite'] })
  queryClient.invalidateQueries({ queryKey: ['activity'] })
  queryClient.invalidateQueries({ queryKey: ['routes'] })
  queryClient.invalidateQueries({ queryKey: ['route'] })
  queryClient.invalidateQueries({ queryKey: ['automation-rules'] })
  queryClient.invalidateQueries({ queryKey: ['rule-preview'] })
}
