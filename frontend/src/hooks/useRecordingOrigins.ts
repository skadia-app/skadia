import { useQueryClient, type QueryKey } from '@tanstack/react-query'
import { useCallback, useSyncExternalStore } from 'react'
import { useTranslation } from 'react-i18next'
import type { Activity, RecordingGroup } from '@/api/types'
import type { ValueCheck } from '@/api/valueCheck'
import { usePendingValueMetrics } from '@/hooks/useActivityValueCheck'
import { useFusionChoices } from '@/hooks/useFusionChoices'
import { canonicalUuid } from '@/lib/uuid'
import { totalOrigins, type ReadState, recordingContext } from '@/lib/valueCheckOrigins'
import { valueCheckQueryKey } from '@/lib/valueCheckQueryKeys'

// Observe invalidation too, including a refetch that has not started yet.
// This must not mount a second observer that triggers the read.
function useReadState(key: QueryKey, displayed: unknown): ReadState {
  const client = useQueryClient()
  const subscribe = useCallback(
    (notify: () => void) =>
      client.getQueryCache().subscribe(event => {
        if (event.type === 'updated' || event.type === 'removed') notify()
      }),
    [client],
  )
  return useSyncExternalStore(subscribe, () => {
    const state = client.getQueryState(key)
    if (!state) return 'ready'
    if (state.fetchStatus !== 'idle') return 'pending'
    if (state.status === 'error') return 'error'
    return state.isInvalidated || state.status === 'pending' || (displayed && state.data !== displayed)
      ? 'pending'
      : 'ready'
  })
}

export function useRecordingOrigins(
  activity: Activity,
  group: RecordingGroup | null | undefined,
  check: ValueCheck | null | undefined,
  id: string,
) {
  const { t } = useTranslation()
  const detail = useReadState(['activity', id], activity)
  const groupState = useReadState(['recording-group', activity.recording_group_id], group)
  const checkState = useReadState(valueCheckQueryKey(id), check)
  const pending = usePendingValueMetrics(id)
  const grouped = !!activity.recording_group_id || !!group
  const currentGroup = grouped && groupState === 'ready' ? group : undefined
  const choices = useFusionChoices(activity, currentGroup, detail === 'ready' && (!grouped || groupState !== 'pending'))
  const context = recordingContext(t, activity, currentGroup, choices.others)
  const { fused, labels } = context
  const groupRead = grouped && groupState === 'ready' && !currentGroup ? 'error' : groupState
  const origins = totalOrigins(t, activity, context, check, { detail, group: groupRead, check: checkState, pending })
  let subtitle: string | undefined
  if (detail === 'ready' && fused) subtitle = t('activityDetail.overview.combined')
  else if (!grouped && !fused) subtitle = t('activityDetail.overview.singleActivity')
  else if (detail !== 'pending' && groupRead !== 'pending') {
    const name = detail === 'ready' && labels.get(canonicalUuid(id))
    subtitle = t('activityDetail.overview.opened', { name: name || t('common.unknown') })
  }
  return { context, origins, subtitle, choices }
}
