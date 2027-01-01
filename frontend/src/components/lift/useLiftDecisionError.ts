import { useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { ApiError } from '@/api/client'
import { invalidateAfterLiftChange } from '@/lib/activityEditInvalidation'
import { useToast } from '@/lib/toast'
import { isLiftRecomputeRunning, liftErrorKey } from './liftErrors'

function apiErrorMessage(err: unknown): string {
  if (err instanceof ApiError) {
    const detail = err.json?.detail ?? err.json?.message
    return typeof detail === 'string' ? detail : err.body || err.message
  }
  return err instanceof Error ? err.message : ''
}

/** Reports a failed decision about lifts of the activity. `follow` comes from useLiftRecompute. */
export function useLiftDecisionError(activityId: string, follow: () => Promise<void>) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const client = useQueryClient()
  return (err: unknown) => {
    const key = liftErrorKey(err)
    addToast({
      type: key ? 'warning' : 'error',
      title: key ? t(key) : apiErrorMessage(err) || t('common.viewLoadError'),
    })
    // Show what the server has stored, also when somebody else changed it.
    invalidateAfterLiftChange(client, activityId)
    if (isLiftRecomputeRunning(err)) void follow()
  }
}
