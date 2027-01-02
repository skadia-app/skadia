import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { keepPreviousData, useInfiniteQuery, useQuery, useQueryClient } from '@tanstack/react-query'
import { useSearchParams } from 'react-router-dom'
import { fetchActivities } from '@/api/activities'
import {
  EMPTY_FILTERS,
  filtersToApiParams,
  filtersToParams,
  paramsToFilters,
  type ActivityFilterState,
} from '@/components/ActivityFilters'
import { useInfiniteScroll } from '@/hooks/useInfiniteScroll'
import { REPORT_OFFLINE } from '@/lib/offlineQuery'
import { useOpenCaseCount } from '@/lib/useOpenCaseCount'

// A size of 0 enables infinite scrolling.
export type PageSize = 20 | 50 | 100 | 0

/** Why there are no rows: still reading, not readable, nothing matches, or the account has no activity. */
type EmptyState = 'loading' | 'error' | 'noMatch' | 'none'

export type SortColumn = 'started_at' | 'distance_m' | 'elevation_gain_m' | 'elapsed_time_s'
type SortDir = 'asc' | 'desc'

// sessionStorage key prefixes for signed-in list preferences.
const SS_CURSORS = 'skadia-activities-cursors'
const SS_LAST_ACTIVITY = 'skadia-last-activity-id'

function cursorContext(filterKey: string, pageSize: PageSize, sortBy: SortColumn, sortDir: SortDir, jumpDate: string) {
  return JSON.stringify([filterKey, pageSize, sortBy, sortDir, jumpDate])
}

function saveCursors(key: string | undefined, cursors: (string | undefined)[], context: string) {
  if (!key) return
  try {
    sessionStorage.setItem(key, JSON.stringify({ version: 1, context, cursors }))
  } catch (_) {
    /* ignore */
  }
}

function loadCursors(key: string | undefined, context: string): (string | undefined)[] | null {
  if (!key) return null
  try {
    const raw = sessionStorage.getItem(key)
    if (!raw) return null
    const stored = JSON.parse(raw)
    if (
      stored?.version !== 1 ||
      stored.context !== context ||
      !Array.isArray(stored.cursors) ||
      !stored.cursors.length ||
      !stored.cursors.every((cursor: unknown) => cursor === null || typeof cursor === 'string')
    ) {
      return null
    }
    return stored.cursors.map((cursor: string | null) => cursor ?? undefined)
  } catch (_) {
    return null
  }
}

function saveLastActivity(key: string | undefined, id: string) {
  if (!key) return
  try {
    sessionStorage.setItem(key, id)
  } catch (_) {
    /* ignore */
  }
}

function loadLastActivity(key: string | undefined): string | null {
  if (!key) return null
  try {
    return sessionStorage.getItem(key)
  } catch (_) {
    return null
  }
}

function clearLastActivity(key: string | undefined) {
  if (!key) return
  try {
    sessionStorage.removeItem(key)
  } catch (_) {
    /* ignore */
  }
}

/**
 * Builds a cursor for a specific date.
 * Format: base64url(RFC3339Nano_timestamp + "|" + uuid)
 */
function buildCursorForDate(dateStr: string, direction: SortDir): string {
  const MAX_UUID = 'ffffffff-ffff-ffff-ffff-ffffffffffff'
  const MIN_UUID = '00000000-0000-0000-0000-000000000000'

  let raw: string
  if (direction === 'desc') {
    raw = dateStr + 'T23:59:59.999999999Z|' + MAX_UUID
  } else {
    raw = dateStr + 'T00:00:00Z|' + MIN_UUID
  }
  return btoa(raw).replace(/\+/g, '-').replace(/\//g, '_')
}

export function useActivitiesListing(clearSelection: () => void, userId: string | undefined) {
  const cursorStorageKey = userId ? `${SS_CURSORS}:${userId}` : undefined
  const lastActivityStorageKey = userId ? `${SS_LAST_ACTIVITY}:${userId}` : undefined
  const queryClient = useQueryClient()
  const [searchParams, setSearchParams] = useSearchParams()

  // Restore page position from URL and sessionStorage cursors.
  const initialPageFromUrl = Math.max(0, (parseInt(searchParams.get('page') ?? '1', 10) || 1) - 1)

  const [initialCursors] = useState(() => {
    const initialFilterKey = JSON.stringify(filtersToApiParams(paramsToFilters(searchParams)) ?? {})
    return loadCursors(cursorStorageKey, cursorContext(initialFilterKey, 20, 'started_at', 'desc', ''))
  })
  const [pageSize, setPageSize] = useState<PageSize>(20)
  const [cursors, setCursors] = useState<(string | undefined)[]>(() => {
    const stored = initialCursors
    if (stored && stored.length > initialPageFromUrl) return stored
    return [undefined]
  })
  const [pageIndex, setPageIndex] = useState(() => {
    const stored = initialCursors
    if (stored && stored.length > initialPageFromUrl) return initialPageFromUrl
    return 0
  })
  // If ?page=X is present but sessionStorage has no cursors, jump after the
  // first render because cursors only become known after fetching.
  const needsMountJumpRef = useRef(
    initialPageFromUrl > 0 && (!initialCursors || initialCursors.length <= initialPageFromUrl),
  )
  const [pageInput, setPageInput] = useState(() => String(pageIndex + 1))
  const [total, setTotal] = useState<number | null>(null)
  const [isJumping, setIsJumping] = useState(false)
  const isJumpingRef = useRef(false)
  /** The page a jump could not reach, until another page or list is shown or the list itself fails. */
  const [failedJump, setFailedJump] = useState<number | null>(null)
  const [jumpDate, setJumpDate] = useState('')
  const [infiniteKey, setInfiniteKey] = useState(0)
  const [infiniteInitialCursor, setInfiniteInitialCursor] = useState<string | undefined>(undefined)

  const [lastActivityId, setLastActivityId] = useState<string | null>(() => loadLastActivity(lastActivityStorageKey))

  // Filter state (persisted in URL)
  const [filters, setFiltersRaw] = useState<ActivityFilterState>(() => paramsToFilters(searchParams))

  // Search with debounce
  const [searchInput, setSearchInput] = useState(filters.search)
  const searchTimerRef = useRef<ReturnType<typeof setTimeout>>(undefined)

  // Sort state
  const [sortBy, setSortBy] = useState<SortColumn | null>(null)
  const [sortDir, setSortDir] = useState<SortDir | null>(null)

  const effectiveSortBy = sortBy ?? 'started_at'
  const effectiveSortDir = sortDir ?? 'desc'

  const isInfinite = pageSize === 0
  const cursor = cursors[pageIndex]

  const apiFilters = useMemo(() => filtersToApiParams(filters), [filters])
  const filterKey = useMemo(() => JSON.stringify(apiFilters ?? {}), [apiFilters])
  const previousFilterKeyRef = useRef(filterKey)

  // A cursor is only reusable for the exact list that produced it. Old
  // unversioned chains cannot establish that context and are rebuilt on mount.
  const context = cursorContext(filterKey, pageSize, effectiveSortBy, effectiveSortDir, jumpDate)
  const jumpContextRef = useRef({ context })
  const cursorRevisionRef = useRef(0)
  useLayoutEffect(() => {
    if (jumpContextRef.current.context !== context) jumpContextRef.current = { context }
  }, [context])
  useEffect(() => {
    // The filter reset below has not run yet in this render. Never associate
    // the previous chain with the new filters while waiting for that reset.
    if (previousFilterKeyRef.current !== filterKey) return
    saveCursors(cursorStorageKey, cursors, context)
  }, [cursorStorageKey, cursors, context, filterKey])

  const previousUrlStateRef = useRef<{ filters: string; pageIndex: number } | undefined>(undefined)
  // Wait for a filter change to reset a later page before writing the URL.
  // Page one (including infinite mode) has no page transition to wait for.
  useEffect(() => {
    if (previousFilterKeyRef.current !== filterKey && pageIndex !== 0) return
    const serializedFilters = filtersToParams(filters).toString()
    const previous = previousUrlStateRef.current
    // Incoming navigation alone must not publish the older list state again.
    if (previous?.filters === serializedFilters && previous.pageIndex === pageIndex) return
    previousUrlStateRef.current = { filters: serializedFilters, pageIndex }

    // Only an explicit filter change replaces filter parameters. Paging keeps
    // the current URL, including values that do not round-trip through filters.
    const filtersChanged = previous !== undefined && previous.filters !== serializedFilters
    const next = new URLSearchParams(filtersChanged ? serializedFilters : searchParams)
    if (pageIndex > 0) {
      next.set('page', String(pageIndex + 1))
    } else {
      next.delete('page')
    }
    if (next.toString() !== searchParams.toString()) {
      setSearchParams(next, { replace: true })
    }
  }, [filters, filterKey, pageIndex, searchParams, setSearchParams])

  const setFilters = setFiltersRaw

  // Debounced search
  const handleSearchChange = useCallback((value: string) => {
    setSearchInput(value)
    if (searchTimerRef.current) clearTimeout(searchTimerRef.current)
    searchTimerRef.current = setTimeout(() => {
      setFiltersRaw(prev => ({ ...prev, search: value }))
    }, 300)
  }, [])

  // Reset only for changed filters, not when mounting a restored list.
  useEffect(() => {
    if (previousFilterKeyRef.current === filterKey) return
    previousFilterKeyRef.current = filterKey
    setCursors([undefined])
    setPageIndex(0)
    setPageInput('1')
    setTotal(null)
    setLastActivityId(null)
    clearLastActivity(lastActivityStorageKey)
    clearSelection()
    if (isInfinite) {
      setInfiniteInitialCursor(undefined)
      setInfiniteKey(prev => prev + 1)
    }
  }, [filterKey]) // eslint-disable-line react-hooks/exhaustive-deps

  // Cycle through ascending, descending and default sort.
  function toggleSort(column: SortColumn) {
    let newSortBy: SortColumn | null
    let newSortDir: SortDir | null

    if (sortBy !== column) {
      newSortBy = column
      newSortDir = 'asc'
    } else if (sortDir === 'asc') {
      newSortBy = column
      newSortDir = 'desc'
    } else if (sortDir === 'desc') {
      newSortBy = null
      newSortDir = null
    } else {
      newSortBy = column
      newSortDir = 'asc'
    }

    setSortBy(newSortBy)
    setSortDir(newSortDir)
    setCursors([undefined])
    setPageIndex(0)
    setPageInput('1')
    setLastActivityId(null)
    clearLastActivity(lastActivityStorageKey)
    clearSelection()
    if (isInfinite) {
      setInfiniteInitialCursor(undefined)
      setInfiniteKey(prev => prev + 1)
    }
    setJumpDate('')
  }

  function sortIndicator(column: SortColumn): string {
    if (sortBy !== column) return ''
    return sortDir === 'asc' ? ' \u25B2' : ' \u25BC'
  }

  const { data: openCaseCount = 0 } = useOpenCaseCount()

  // Page-based list.
  const {
    data: pageData,
    isPending: pagePending,
    isFetching: pageFetching,
    isError: pageFailed,
    isPlaceholderData,
    refetch: refetchPage,
  } = useQuery({
    queryKey: ['activities', cursor, pageSize, effectiveSortBy, effectiveSortDir, filterKey],
    queryFn: () => fetchActivities(cursor, pageSize as number, effectiveSortBy, effectiveSortDir, apiFilters),
    enabled: !isInfinite,
    placeholderData: keepPreviousData,
    ...REPORT_OFFLINE,
  })

  useLayoutEffect(() => {
    if (isInfinite || !pageData || isPlaceholderData) return
    setTotal(pageData.total)
    const nextCursor = pageData.next_cursor ?? undefined
    // Invalidate walks before an asynchronous response can republish a replaced prefix.
    if (pageIndex + 1 < cursors.length && (nextCursor === undefined || cursors[pageIndex + 1] !== nextCursor)) {
      cursorRevisionRef.current += 1
    }
    setCursors(prev => {
      // A filter reset may already have replaced this render's cursor chain.
      if (pageIndex >= prev.length || prev[pageIndex] !== cursor) return prev
      if (prev[pageIndex + 1] === nextCursor && (nextCursor !== undefined || prev.length === pageIndex + 1)) {
        return prev
      }
      // Only a matching successor proves that the stored suffix is still valid.
      const next = prev.slice(0, pageIndex + 1)
      if (nextCursor !== undefined) next.push(nextCursor)
      return next
    })
  }, [pageData, pageIndex, cursor, cursors, isInfinite, isPlaceholderData])

  // Infinite list.
  const infiniteQuery = useInfiniteQuery({
    queryKey: ['activities-infinite', infiniteKey, effectiveSortBy, effectiveSortDir, filterKey],
    queryFn: ({ pageParam }) =>
      fetchActivities(pageParam as string | undefined, 20, effectiveSortBy, effectiveSortDir, apiFilters),
    initialPageParam: infiniteInitialCursor as string | undefined,
    getNextPageParam: last => last.next_cursor ?? undefined,
    enabled: isInfinite,
    placeholderData: keepPreviousData,
    ...REPORT_OFFLINE,
  })
  const {
    data: infiniteData,
    hasNextPage,
    isPending: infinitePending,
    isFetching: infiniteFetching,
    isError: infiniteFailed,
    isPlaceholderData: infinitePlaceholder,
  } = infiniteQuery
  const {
    sentinelRef,
    retryLoad: retryInfinite,
    isLoadingMore,
  } = useInfiniteScroll(infiniteQuery, {
    enabled: isInfinite,
    rootMargin: '200px',
  })

  useEffect(() => {
    // Rows kept from the previous list say nothing about the one being read.
    if (!infinitePlaceholder && infiniteData?.pages[0]?.total != null) setTotal(infiniteData.pages[0].total)
  }, [infiniteData, infinitePlaceholder])

  useEffect(() => setFailedJump(null), [context, pageIndex, pageFailed])

  // Pagination navigation.
  function goToPage(idx: number) {
    if (idx < 0) return
    // Cursor already in state → navigate directly
    if (idx < cursors.length) {
      setPageIndex(idx)
      setPageInput(String(idx + 1))
      clearSelection()
      return
    }
    // Race condition: button is enabled because pageData.next_cursor != null,
    // but the useEffect that stores it in cursors hasn't run yet after the render.
    // Store the cursor inline so navigation succeeds immediately.
    if (idx === cursors.length && pageData?.next_cursor != null) {
      setCursors(prev => {
        const next = [...prev]
        next[idx] = pageData!.next_cursor!
        return next
      })
      setPageIndex(idx)
      setPageInput(String(idx + 1))
      clearSelection()
    }
  }

  // A list can get shorter than the page shown, for example after deleting.
  const pastTheEnd =
    !isInfinite && pageIndex > 0 && !!pageData && !isPlaceholderData && !pageFailed && pageData.activities.length === 0
  useLayoutEffect(() => {
    // After a filter change the reset to the first page runs after this effect.
    // Until then the old page can have a cached answer for the new filters.
    if (previousFilterKeyRef.current !== filterKey) return
    if (pastTheEnd && !pageFetching) goToPage(pageIndex - 1)
  }, [pastTheEnd, pageFetching, pageIndex, filterKey]) // eslint-disable-line react-hooks/exhaustive-deps

  function onPageSizeChange(size: PageSize) {
    setPageSize(size)
    if (jumpDate) {
      const dateCursor = buildCursorForDate(jumpDate, effectiveSortDir)
      if (size === 0) {
        setInfiniteInitialCursor(dateCursor)
        setInfiniteKey(prev => prev + 1)
      } else {
        setCursors([dateCursor])
      }
    } else {
      setCursors([undefined])
      setInfiniteInitialCursor(undefined)
      setInfiniteKey(prev => prev + 1)
    }
    setPageIndex(0)
    setPageInput('1')
    clearSelection()
  }

  async function jumpToPage(targetIdx: number) {
    if (targetIdx < 0) targetIdx = 0

    if (targetIdx < cursors.length) {
      goToPage(targetIdx)
      return
    }

    // Prevent parallel jump calls: setState is async, so we use a ref as immediate guard
    if (isJumpingRef.current) return
    isJumpingRef.current = true
    setIsJumping(true)
    setFailedJump(null)
    const jumpContext = jumpContextRef.current
    const cursorRevision = cursorRevisionRef.current
    let localCursors = [...cursors]
    try {
      while (localCursors.length <= targetIdx) {
        const cur = localCursors[localCursors.length - 1]
        const data = await queryClient.fetchQuery({
          queryKey: ['activities', cur, pageSize, effectiveSortBy, effectiveSortDir, filterKey],
          queryFn: () => fetchActivities(cur, pageSize as number, effectiveSortBy, effectiveSortDir, apiFilters),
          networkMode: REPORT_OFFLINE.networkMode,
        })
        // A cursor walk belongs to the list that started it, not to later filters.
        if (jumpContextRef.current !== jumpContext) return
        if (cursorRevisionRef.current !== cursorRevision) {
          setPageInput(String(pageIndex + 1))
          return
        }
        if (!data.next_cursor) {
          targetIdx = localCursors.length - 1
          break
        }
        localCursors = [...localCursors, data.next_cursor]
      }
      setCursors(localCursors)
      setPageIndex(targetIdx)
      setPageInput(String(targetIdx + 1))
      clearSelection()
    } catch (_) {
      if (jumpContextRef.current !== jumpContext) return
      setPageInput(String(pageIndex + 1))
      setFailedJump(targetIdx)
    } finally {
      isJumpingRef.current = false
      setIsJumping(false)
    }
  }

  function submitPageInput(raw: string) {
    const n = parseInt(raw, 10)
    if (isNaN(n)) {
      setPageInput(String(pageIndex + 1))
      return
    }
    void jumpToPage(n - 1)
  }

  // Restore URL page when sessionStorage was empty, once on mount.
  useEffect(() => {
    if (needsMountJumpRef.current) {
      needsMountJumpRef.current = false
      void jumpToPage(initialPageFromUrl)
    }
  }, []) // eslint-disable-line react-hooks/exhaustive-deps

  // Date jump.
  const isDateJumpEnabled = sortBy === null || sortBy === 'started_at'

  function handleJumpDateChange(dateStr: string) {
    if (!dateStr) {
      resetDateJump()
      return
    }
    setJumpDate(dateStr)
    if (dateStr.length === 10) {
      const year = parseInt(dateStr.substring(0, 4), 10)
      if (year >= 1900 && !isNaN(Date.parse(dateStr + 'T00:00:00'))) {
        performDateJump(dateStr)
      }
    }
  }

  function performDateJump(dateStr: string) {
    const dateCursor = buildCursorForDate(dateStr, effectiveSortDir)
    if (isInfinite) {
      setInfiniteInitialCursor(dateCursor)
      setInfiniteKey(prev => prev + 1)
    } else {
      setCursors([dateCursor])
      setPageIndex(0)
      setPageInput('1')
    }
    clearSelection()
  }

  function resetDateJump() {
    setJumpDate('')
    if (isInfinite) {
      setInfiniteInitialCursor(undefined)
      setInfiniteKey(prev => prev + 1)
    } else {
      setCursors([undefined])
      setPageIndex(0)
      setPageInput('1')
    }
    clearSelection()
  }

  // Data.
  const activities = isInfinite ? (infiniteData?.pages.flatMap(p => p.activities) ?? []) : (pageData?.activities ?? [])
  const isFetching = isInfinite ? infiniteFetching : pageFetching
  const totalPages = total != null && pageSize > 0 ? Math.ceil(total / pageSize) : null
  const maxNavigablePage = cursors.length
  const loadFailed = isInfinite ? infiniteFailed : pageFailed

  function emptyState(): EmptyState | null {
    if (activities.length > 0) return null
    // Rows kept from the previous list say nothing about the one being read.
    if (isInfinite ? infinitePending || infinitePlaceholder : pagePending || isPlaceholderData || pastTheEnd)
      return 'loading'
    if (loadFailed) return 'error'
    if (jumpDate || filtersToParams(filters).toString()) return 'noMatch'
    // The list may have got rows since this page was read.
    return (isInfinite ? infiniteData?.pages[0]?.total : pageData?.total) === 0 ? 'none' : null
  }

  function retryLoad() {
    if (isInfinite) retryInfinite()
    else void refetchPage()
  }

  function resetListFilters() {
    clearTimeout(searchTimerRef.current)
    setSearchInput('')
    setFiltersRaw(EMPTY_FILTERS)
    resetDateJump()
  }

  function visitActivity(id: string) {
    saveLastActivity(lastActivityStorageKey, id)
    setLastActivityId(id)
  }

  return {
    activities,
    filters,
    setFilters,
    searchInput,
    handleSearchChange,
    sortBy,
    sortIndicator,
    toggleSort,
    pageSize,
    onPageSizeChange,
    isInfinite,
    emptyState: emptyState(),
    loadFailed,
    retryLoad,
    resetListFilters,
    isFetching,
    isLoadingMore,
    hasNextPage,
    showsPreviousList: isInfinite ? infinitePlaceholder : isPlaceholderData,
    sentinelRef,
    total,
    totalPages,
    maxNavigablePage,
    nextPageDisabled: isJumping || (pageData?.next_cursor == null && pageIndex + 1 >= cursors.length),
    pageIndex,
    pageInput,
    setPageInput,
    isJumping,
    failedJumpPage: failedJump === null ? null : failedJump + 1,
    retryJump: () => failedJump !== null && void jumpToPage(failedJump),
    goToPage,
    submitPageInput,
    jumpDate,
    isDateJumpEnabled,
    handleJumpDateChange,
    resetDateJump,
    lastActivityId,
    visitActivity,
    openCaseCount,
  }
}
