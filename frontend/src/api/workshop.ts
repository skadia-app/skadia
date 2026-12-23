import { deleteComponent } from './gear'
import type {
  WorkshopCommitRequest,
  WorkshopPreview,
  WorkshopQuery,
  WorkshopRequest,
  WorkshopResult,
  WorkshopView,
} from './workshopTypes'
import { type InfiniteData, useInfiniteQuery, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ApiError, apiClient } from '@/api/client'
import { useCallback, useEffect, useMemo } from 'react'
import { useTranslation } from 'react-i18next'
import { authSession, useAuthSessionRevision } from '@/lib/authSession'
import { localizeCareNames } from '@/lib/careNames'
import { WORKSHOP_PAGE_LIMIT } from './workshopGuard'
import { useCurrentUserId } from '@/providers/UserProvider'
import { GEAR_READ_KEYS } from '@/lib/queryKeys'

export type * from './workshopTypes'

const workshopPath = '/gear/workshop'

export function fetchWorkshop(query: WorkshopQuery & { cursor?: string }, signal?: AbortSignal): Promise<WorkshopView> {
  const params = new URLSearchParams()
  for (const [key, value] of Object.entries(query)) {
    if (value !== undefined && value !== '') params.set(key, String(value))
  }
  const search = params.toString()
  return apiClient(workshopPath + (search ? `?${search}` : ''), { signal })
}

function previewWorkshop(request: WorkshopRequest): Promise<WorkshopPreview> {
  return apiClient(`${workshopPath}/preview`, { method: 'POST', body: request, retryAfterRefresh: true })
}

function commitWorkshop(request: WorkshopCommitRequest): Promise<WorkshopResult> {
  return apiClient(`${workshopPath}/commit`, { method: 'POST', body: request, retryAfterRefresh: true })
}

function dismissWorkshopRestoreNotice(id: string): Promise<{ id: string }> {
  return apiClient(`${workshopPath}/restore-notices/${encodeURIComponent(id)}/dismiss`, { method: 'POST' })
}

const workshopQueryKey = (userId: string, session: number) => ['workshop', userId, session] as const

/**
 * The account and session a component works in. Reads and writes that outlive a sign-out or an account change
 * are refused, and invalidation reaches only this account's workshop.
 */
export function useWorkshopScope() {
  const user = useCurrentUserId()
  const session = useAuthSessionRevision()
  const client = useQueryClient()
  return useMemo(() => {
    const key = workshopQueryKey(user, session)
    const active = () => authSession.revision === session
    return {
      key,
      signedIn: user !== 'anon',
      /** Whether the session the component was rendered in still runs. */
      active,
      async run<T>(work: () => Promise<T>): Promise<T> {
        if (!active()) throw new ApiError(401, 'Unauthorized')
        const result = await work()
        if (!active()) throw new ApiError(401, 'Unauthorized')
        return result
      },
      /** Reads the workshop again, with other reads by the first part of their key. */
      async invalidate(others: readonly string[] = []) {
        if (!active()) return
        await Promise.all(
          [key, ...others.map(other => [other])].map(queryKey => client.invalidateQueries({ queryKey })),
        )
      },
    }
  }, [user, session, client])
}

function shouldRetry(failures: number, error: Error) {
  return failures < 2 && !(error instanceof ApiError && error.status < 500)
}

/** Keeps default names of tasks and measurement series in the display language wherever a view is read. */
function useLocalizedView() {
  const { t, i18n } = useTranslation()
  const { language } = i18n
  return useCallback((view: WorkshopView) => localizeCareNames(view, t, language), [t, language])
}

export function useWorkshop(query: WorkshopQuery, enabled = true) {
  const scope = useWorkshopScope()
  const select = useLocalizedView()
  return useQuery({
    queryKey: [...scope.key, query],
    queryFn: ({ signal }) => scope.run(() => fetchWorkshop(query, signal)),
    select,
    enabled: enabled && scope.signedIn,
    retry: shouldRetry,
  })
}

export function useWorkshopPages(query: WorkshopQuery, enabled = true) {
  const scope = useWorkshopScope()
  const localize = useLocalizedView()
  const result = useInfiniteQuery({
    queryKey: [...scope.key, 'pages', query],
    queryFn: ({ signal, pageParam }) => scope.run(() => fetchWorkshop({ ...query, cursor: pageParam }, signal)),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: page => page.nextCursor || undefined,
    select: useCallback(
      (data: InfiniteData<WorkshopView, string | undefined>) => ({ ...data, pages: data.pages.map(localize) }),
      [localize],
    ),
    enabled: enabled && scope.signedIn,
    retry: shouldRetry,
  })
  // A page belongs to the state its predecessors were read from. When the workshop changed in between, the server
  // refuses the next page; the list then starts over instead of asking for the same page again.
  const { isFetchNextPageError, error, refetch } = result
  const outdated = isFetchNextPageError && error instanceof ApiError && error.status === 409
  useEffect(() => {
    if (outdated) void refetch()
  }, [outdated, refetch])
  return result
}

/** Reads the current state of the workshop past the cache, for a request that must start from it. */
export function useWorkshopRevision() {
  const scope = useWorkshopScope()
  return useCallback(async () => (await scope.run(() => fetchWorkshop({ limit: 1 }))).revision, [scope])
}

/**
 * Reads every piece of equipment and every part with its complete record past the cache, all of one revision. Changes
 * built from older rows are applied to these. `asOf` reads the records in force at an earlier instant.
 */
export function useCurrentInventory() {
  const scope = useWorkshopScope()
  const localize = useLocalizedView()
  return useCallback(
    (asOf?: string) =>
      scope.run(async () => {
        const query = { view: 'inventory', mount: 'all', detail: true, limit: WORKSHOP_PAGE_LIMIT, asOf } as const
        let page = localize(await fetchWorkshop(query))
        const { revision, rotations } = page
        const rows = [...page.items]
        while (page.nextCursor) {
          page = localize(await fetchWorkshop({ ...query, cursor: page.nextCursor }))
          if (page.revision !== revision) throw new ApiError(409, 'workshop_changed')
          rows.push(...page.items)
        }
        return { revision, rows, rotations }
      }),
    [scope, localize],
  )
}

export function usePreviewWorkshop() {
  const scope = useWorkshopScope()
  return useMutation({
    mutationKey: [...scope.key, 'preview'],
    networkMode: 'always',
    mutationFn: (request: WorkshopRequest) => scope.run(() => previewWorkshop(request)),
    retry: false,
  })
}

/** Reads outside the workshop view that a workshop commit can change. */
export const workshopCommitReads = [
  ...GEAR_READ_KEYS,
  'gear-schema',
  'gear-documents',
  'gear-for-transfer',
  'gear-duplicate-candidates',
  'gear-distinct-pairs',
  'pending-review-gear',
  'activity',
  'activities',
] as const

export function useCommitWorkshop() {
  const scope = useWorkshopScope()
  return useMutation({
    mutationKey: [...scope.key, 'commit'],
    networkMode: 'always',
    mutationFn: (request: WorkshopCommitRequest) => scope.run(() => commitWorkshop(request)),
    retry: false,
    // A commit can create, rename, retire or merge equipment, change its
    // documents and settle gear assignments of activities.
    onSuccess: () => scope.invalidate(workshopCommitReads),
  })
}

/** Deletes a part an import proposes; it never entered the journal, so no preview is needed. */
export function useDiscardProposal() {
  const scope = useWorkshopScope()
  return useMutation({
    mutationKey: [...scope.key, 'discardProposal'],
    mutationFn: (id: string) => scope.run(() => deleteComponent(id)),
    retry: false,
    onSuccess: () => scope.invalidate(),
  })
}

/** Closes a restore notice of the review; the workshop reads again afterwards. */
export function useDismissRestoreNotice() {
  const scope = useWorkshopScope()
  return useMutation({
    mutationKey: [...scope.key, 'dismissRestoreNotice'],
    mutationFn: (id: string) => scope.run(() => dismissWorkshopRestoreNotice(id)),
    retry: false,
    onSuccess: () => scope.invalidate(),
  })
}
