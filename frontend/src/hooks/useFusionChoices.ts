import { type QueryState, useQueryClient } from '@tanstack/react-query'
import { useMemo, useState, useSyncExternalStore } from 'react'
import { fetchActivity } from '@/api/activities'
import type { Activity, RecordingGroup } from '@/api/types'
import { CORE_FUSION_FIELDS } from '@/components/fusion/FusionFieldTable'
import { ACTIVITY_DETAIL_FRESH_MS, matchesRecording } from '@/lib/recordingLabels'
import { canonicalUuid, sameId, UUID_PATTERN } from '@/lib/uuid'

function savedChoices(activity: Activity, group?: RecordingGroup | null) {
  const valid = new Set<string>()
  const fields = CORE_FUSION_FIELDS.map(({ key, labelKey }) => {
    const ids = new Set<string>()
    let invalid = false
    for (const pair of activity.fusion_memberships ?? []) {
      if (pair.field_key !== key) continue
      if (!UUID_PATTERN.test(pair.source_id) || sameId(pair.source_id, activity.id)) {
        invalid = true
        continue
      }
      const id = canonicalUuid(pair.source_id)
      ids.add(id)
      valid.add(id)
    }
    return { key, labelKey, ids: [...ids], invalid }
  })
  const tabs = new Set(group?.members.map(member => canonicalUuid(member.activity_id)))
  return { fields, mayLoad: valid.size <= 6, extraIds: [...valid].filter(id => !tabs.has(id)).sort() }
}

type DetailState = QueryState<Activity> | undefined

/** Read the same details as the activity page, without mounting queries that refetch on invalidation or focus. */
function useDetails(ids: readonly string[]) {
  const client = useQueryClient()
  const cache = client.getQueryCache()
  const snapshot = useMemo(() => {
    let last: DetailState[] | undefined
    return () => {
      const current = ids.map(id => client.getQueryState<Activity>(['activity', id]))
      if (last && current.every((state, i) => state === last?.[i])) return last
      last = current
      return current
    }
  }, [client, ids])
  return useSyncExternalStore(cache.subscribe, snapshot)
}

function fresh(state: DetailState) {
  return (
    state?.status === 'success' && !state.isInvalidated && Date.now() - state.dataUpdatedAt < ACTIVITY_DETAIL_FRESH_MS
  )
}

const EMPTY: string[] = []

export function useFusionChoices(activity: Activity, group: RecordingGroup | null | undefined, available: boolean) {
  const client = useQueryClient()
  const [opened, setOpened] = useState<{ id: string; user: string } | null>(null)
  const open = opened?.id === activity.id && opened.user === activity.user_id
  // Forget an expansion when leaving its recording, even on a cached round trip.
  if (opened && !open) setOpened(null)
  const choices = useMemo(() => savedChoices(activity, group), [activity, group])
  const ids = open && available ? choices.extraIds : EMPTY
  const states = useDetails(ids)
  const others = new Map<string, Activity | undefined>()
  const loading = new Set<string>()
  ids.forEach((id, i) => {
    const state = states[i]
    if (state?.fetchStatus === 'fetching') loading.add(id)
    const current = state?.fetchStatus === 'idle' && fresh(state)
    others.set(id, current && matchesRecording(state.data, id, activity.user_id) ? state.data : undefined)
  })

  // Only a deliberate opening initiates requests. The shared client still handles a session refresh.
  function toggle() {
    setOpened(open ? null : { id: activity.id, user: activity.user_id })
    if (open || !available || !choices.mayLoad) return
    const userId = activity.user_id
    for (const id of choices.extraIds) {
      const queryKey = ['activity', id]
      const cached = client.getQueryState<Activity>(queryKey)
      if (cached && cached.fetchStatus !== 'idle') continue
      if (fresh(cached)) continue
      void client.prefetchQuery({
        queryKey,
        retry: false,
        staleTime: 0,
        queryFn: async () => {
          const detail = await fetchActivity(id)
          if (!matchesRecording(detail, id, userId)) throw new Error('Unconfirmed recording')
          return detail
        },
      })
    }
  }

  return { fields: choices.fields, others, loading, open, toggle, available }
}
