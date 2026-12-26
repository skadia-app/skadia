import { useMutation, useMutationState, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { recomputeSegment } from '@/api/segments'
import type { ActiveJobsResponse } from '@/api/jobs'
import { hasOwnSegmentRecalculation } from '@/lib/jobLabels'
import { useToast } from '@/lib/toast'
import { useActiveJobs } from '@/lib/useActiveJobs'
import { invalidateSegmentResults } from '@/lib/valueCheckInvalidation'

export function useSegmentRecalculation(userId?: string) {
  const client = useQueryClient()
  const { t } = useTranslation()
  const { addToast } = useToast()
  const { jobs } = useActiveJobs()
  const mutationKey = ['segment-recompute', userId]
  const { mutate: start } = useMutation({
    mutationKey,
    mutationFn: recomputeSegment,
    onMutate: () => ({ jobsKnown: !!client.getQueryData(['active-jobs']) }),
    onSuccess: async ({ run_id }, _segmentId, { jobsKnown }) => {
      // A short run may already be finished when the server confirms the start.
      await client.invalidateQueries({ queryKey: ['active-jobs'] })
      if (jobsKnown) return
      // If the first job list already shows the run as finished, nobody sees it end.
      const jobs = client.getQueryData<ActiveJobsResponse>(['active-jobs'])?.jobs
      if (jobs?.some(job => job.id === run_id && job.status !== 'running')) invalidateSegmentResults(client)
    },
    onError: () => addToast({ type: 'error', title: t('segmentDetail.toasts.recomputeFailed'), duration: 0 }),
  })
  // The list can start several requests before the first one returns.
  const pending = useMutationState({
    filters: { mutationKey, status: 'pending' },
    select: mutation => mutation.state.variables,
  })
  const hasOwnRun = (segmentId?: string) => hasOwnSegmentRecalculation(jobs, segmentId, userId)
  const isRecomputing = (segmentId?: string) => pending.includes(segmentId) || hasOwnRun(segmentId)
  return { start, hasOwnRun, isRecomputing }
}
