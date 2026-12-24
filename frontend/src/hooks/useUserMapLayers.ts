import { useCallback, useMemo } from 'react'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import {
  fetchUserMapLayers,
  createUserMapLayer,
  patchUserMapLayer,
  deleteUserMapLayer,
  bulkSortUserMapLayers,
  type UserMapLayer,
  type UserMapLayerChanges,
} from '@/api/mapLayers'
import { ANONYMOUS_USER_ID, useCurrentUserId } from '@/providers/UserProvider'

export function useUserMapLayers() {
  // user_id in the query key prevents cross-user cache hits if logout clear()
  // ever fails — defense-in-depth for the multi-user safety guarantee.
  const userId = useCurrentUserId()
  // `select` runs on every cache read and guarantees consumers always see an
  // array, even if the cache holds a null (e.g. a JSON `null` slipping past
  // fetchUserMapLayers, or a stale cache entry written by older code).
  // Without this, a null cache value would survive past the `data = []`
  // default at call sites (which only triggers on `undefined`).
  return useQuery<UserMapLayer[] | null, Error, UserMapLayer[]>({
    queryKey: ['user-map-layers', userId],
    queryFn: fetchUserMapLayers,
    // Public pages have no user and no own maps.
    enabled: userId !== ANONYMOUS_USER_ID,
    staleTime: 60_000,
    refetchOnWindowFocus: 'always',
    select: data => data ?? [],
  })
}

export interface UpdateUserMapLayerVars {
  id: number
  body: UserMapLayerChanges
  optimisticPrev?: UserMapLayer[]
}

/** What the layer list changes on an own overlay. */
export type UserMapLayerDisplay = Partial<Pick<UserMapLayer, 'enabled' | 'default_opacity'>>

export function useUserMapLayersMutations() {
  const qc = useQueryClient()
  const userId = useCurrentUserId()
  const queryKey = useMemo(() => ['user-map-layers', userId] as const, [userId])
  const invalidate = () => qc.invalidateQueries({ queryKey })
  // A failure can mean that the list is outdated, for example because another tab
  // has used up the limit. The message does not wait for the new list.
  const refresh = { onSuccess: invalidate, onError: () => void invalidate() }
  const create = useMutation({ mutationFn: createUserMapLayer, ...refresh })
  const update = useMutation({
    mutationKey: ['user-map-layer-update'],
    mutationFn: ({ id, body }: UpdateUserMapLayerVars) => patchUserMapLayer(id, body),
    onMutate: async vars => {
      await qc.cancelQueries({ queryKey })
      return {
        prev: vars.optimisticPrev ?? qc.getQueryData<UserMapLayer[]>(queryKey),
      }
    },
    onError: (_err, _vars, ctx) => {
      if (ctx?.prev) qc.setQueryData(queryKey, ctx.prev)
    },
    onSettled: () => {
      if (qc.isMutating({ mutationKey: ['user-map-layer-update'] }) === 1) {
        invalidate()
      }
    },
  })
  const remove = useMutation({ mutationFn: deleteUserMapLayer, ...refresh })
  const sort = useMutation({ mutationFn: bulkSortUserMapLayers, ...refresh })

  /** Shows a change in every list and on the map without saving it, for example while a slider moves. */
  const preview = useCallback(
    (id: number, changes: UserMapLayerDisplay) => {
      qc.setQueryData<UserMapLayer[]>(queryKey, old =>
        (old ?? []).map(layer => (layer.id === id ? { ...layer, ...changes } : layer)),
      )
    },
    [qc, queryKey],
  )

  /** Shows a change at once and saves it. */
  const updateOptimistic = useCallback(
    (id: number, changes: UserMapLayerDisplay) => {
      void qc.cancelQueries({ queryKey })
      const optimisticPrev = qc.getQueryData<UserMapLayer[]>(queryKey)
      preview(id, changes)
      update.mutate({ id, body: changes, optimisticPrev })
    },
    [qc, queryKey, preview, update.mutate],
  )

  return {
    create,
    update,
    preview,
    updateOptimistic,
    remove,
    sort,
  }
}
