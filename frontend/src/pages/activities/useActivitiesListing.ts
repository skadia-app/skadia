import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { keepPreviousData, useInfiniteQuery, useQuery, useQueryClient } from '@tanstack/react-query'
import { useSearchParams } from 'react-router-dom'
import { fetchActivities } from '@/api/activities'
import { fetchRecordingGroups } from '@/api/recordingGroups'
import {
  filtersToApiParams,
  filtersToParams,
  paramsToFilters,
  type ActivityFilterState,
} from '@/components/ActivityFilters'

// A size of 0 enables infinite scrolling.
export type PageSize = 20 | 50 | 100 | 0

export type SortColumn = 'started_at' | 'distance_m' | 'elevation_gain_m' | 'elapsed_time_s'
type SortDir = 'asc' | 'desc'

// sessionStorage keys for pagination persistence.
const SS_CURSORS = 'skadia-activities-cursors'
const SS_LAST_ACTIVITY = 'skadia-last-activity-id'

function saveCursors(cursors: (string | undefined)[]) {
  try {
    sessionStorage.setItem(SS_CURSORS, JSON.stringify(cursors))
  } catch (_) {
    /* ignore */
  }
}

function loadCursors(): (string | undefined)[] | null {
  try {
    const raw = sessionStorage.getItem(SS_CURSORS)
    if (!raw) return null
    return JSON.parse(raw) as (string | undefined)[]
  } catch (_) {
    return null
  }
}

function saveLastActivity(id: string) {
  try {
    sessionStorage.setItem(SS_LAST_ACTIVITY, id)
  } catch (_) {
    /* ignore */
  }
}

function loadLastActivity(): string | null {
  try {
    return sessionStorage.getItem(SS_LAST_ACTIVITY)
  } catch (_) {
    return null
  }
}

function clearLastActivity() {
  try {
    sessionStorage.removeItem(SS_LAST_ACTIVITY)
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

export function useActivitiesListing(clearSelection: () => void) {
  const queryClient = useQueryClient()
  const [searchParams, setSearchParams] = useSearchParams()

  // Restore page position from URL and sessionStorage cursors.
  const initialPageFromUrl = Math.max(0, (parseInt(searchParams.get('page') ?? '1', 10) || 1) - 1)

  const [pageSize, setPageSize] = useState<PageSize>(20)
  const [cursors, setCursors] = useState<(string | undefined)[]>(() => {
    const stored = loadCursors()
    if (stored && stored.length > initialPageFromUrl) return stored
    return [undefined]
  })
  const [pageIndex, setPageIndex] = useState(() => {
    const stored = loadCursors()
    if (stored && stored.length > initialPageFromUrl) return initialPageFromUrl
    return 0
  })
  // If ?page=X is present but sessionStorage has no cursors, jump after the
  // first render because cursors only become known after fetching.
  const needsMountJumpRef = useRef(
    initialPageFromUrl > 0 &&
      (() => {
        const s = loadCursors()
        return !s || s.length <= initialPageFromUrl
      })(),
  )
  const [pageInput, setPageInput] = useState(() => String(pageIndex + 1))
  const [total, setTotal] = useState<number | null>(null)
  const [isJumping, setIsJumping] = useState(false)
  const isJumpingRef = useRef(false)
  const [jumpDate, setJumpDate] = useState('')
  const [infiniteKey, setInfiniteKey] = useState(0)
  const [infiniteInitialCursor, setInfiniteInitialCursor] = useState<string | undefined>(undefined)

  const [lastActivityId, setLastActivityId] = useState<string | null>(() => loadLastActivity())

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

  // Persist the cursor chain in session storage.
  useEffect(() => {
    saveCursors(cursors)
  }, [cursors])

  // Write page number into the URL.
  useEffect(() => {
    setSearchParams(
      prev => {
        const next = new URLSearchParams(prev)
        if (pageIndex === 0) {
          next.delete('page')
        } else {
          next.set('page', String(pageIndex + 1))
        }
        return next
      },
      { replace: true },
    )
  }, [pageIndex]) // eslint-disable-line react-hooks/exhaustive-deps

  // Update URL when filters change
  const setFilters = useCallback(
    (next: ActivityFilterState) => {
      setFiltersRaw(next)
      const p = filtersToParams(next)
      setSearchParams(p, { replace: true })
    },
    [setSearchParams],
  )

  // Debounced search
  const handleSearchChange = useCallback(
    (value: string) => {
      setSearchInput(value)
      if (searchTimerRef.current) clearTimeout(searchTimerRef.current)
      searchTimerRef.current = setTimeout(() => {
        setFiltersRaw(prev => {
          const next = { ...prev, search: value }
          setSearchParams(filtersToParams(next), { replace: true })
          return next
        })
      }, 300)
    },
    [setSearchParams],
  )

  // Reset pagination when filters change
  useEffect(() => {
    setCursors([undefined])
    setPageIndex(0)
    setPageInput('1')
    setTotal(null)
    setLastActivityId(null)
    clearLastActivity()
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
    clearLastActivity()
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

  // Fusion candidate badge.
  const { data: fusionData } = useQuery({
    queryKey: ['recording-groups-badge'],
    queryFn: () => fetchRecordingGroups(1000),
    staleTime: 60_000,
  })
  const fusionCount = fusionData?.length ?? 0

  // Page-based list.
  const {
    data: pageData,
    isLoading: pageLoading,
    isFetching: pageFetching,
    isPlaceholderData,
  } = useQuery({
    queryKey: ['activities', cursor, pageSize, effectiveSortBy, effectiveSortDir, filterKey],
    queryFn: () => fetchActivities(cursor, pageSize as number, effectiveSortBy, effectiveSortDir, apiFilters),
    enabled: !isInfinite,
    placeholderData: keepPreviousData,
  })

  useEffect(() => {
    if (!pageData || isPlaceholderData) return
    setTotal(pageData.total)
    if (pageData.next_cursor != null && cursors[pageIndex + 1] == null) {
      setCursors(prev => {
        const next = [...prev]
        next[pageIndex + 1] = pageData.next_cursor!
        return next
      })
    }
  }, [pageData, pageIndex, isPlaceholderData]) // eslint-disable-line react-hooks/exhaustive-deps

  // Infinite list.
  const {
    data: infiniteData,
    fetchNextPage,
    hasNextPage,
    isFetchingNextPage,
    isLoading: infiniteLoading,
    isFetching: infiniteFetching,
  } = useInfiniteQuery({
    queryKey: ['activities-infinite', infiniteKey, effectiveSortBy, effectiveSortDir, filterKey],
    queryFn: ({ pageParam }) =>
      fetchActivities(pageParam as string | undefined, 20, effectiveSortBy, effectiveSortDir, apiFilters),
    initialPageParam: infiniteInitialCursor as string | undefined,
    getNextPageParam: last => last.next_cursor ?? undefined,
    enabled: isInfinite,
    placeholderData: keepPreviousData,
  })

  useEffect(() => {
    if (infiniteData?.pages[0]?.total != null) setTotal(infiniteData.pages[0].total)
  }, [infiniteData])

  // Infinite-scroll sentinel
  const sentinelRef = useRef<HTMLDivElement>(null)
  useEffect(() => {
    if (!isInfinite || !sentinelRef.current) return
    const el = sentinelRef.current
    const observer = new IntersectionObserver(
      entries => {
        if (entries[0]?.isIntersecting && hasNextPage && !isFetchingNextPage) {
          void fetchNextPage()
        }
      },
      { rootMargin: '200px' },
    )
    observer.observe(el)
    return () => observer.disconnect()
  }, [isInfinite, hasNextPage, isFetchingNextPage, fetchNextPage])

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
    let localCursors = [...cursors]
    try {
      while (localCursors.length <= targetIdx) {
        const cur = localCursors[localCursors.length - 1]
        const data = await queryClient.fetchQuery({
          queryKey: ['activities', cur, pageSize, effectiveSortBy, effectiveSortDir, filterKey],
          queryFn: () => fetchActivities(cur, pageSize as number, effectiveSortBy, effectiveSortDir, apiFilters),
        })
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
  const isLoading = isInfinite ? infiniteLoading : pageLoading
  const isFetching = isInfinite ? infiniteFetching : pageFetching
  const totalPages = total != null && pageSize > 0 ? Math.ceil(total / pageSize) : null
  const maxNavigablePage = cursors.length

  function visitActivity(id: string) {
    saveLastActivity(id)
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
    isLoading,
    isFetching,
    isFetchingNextPage,
    hasNextPage,
    sentinelRef,
    total,
    totalPages,
    maxNavigablePage,
    nextPageDisabled: isJumping || (pageData?.next_cursor == null && pageIndex + 1 >= cursors.length),
    pageIndex,
    pageInput,
    setPageInput,
    isJumping,
    goToPage,
    submitPageInput,
    jumpDate,
    isDateJumpEnabled,
    handleJumpDateChange,
    resetDateJump,
    lastActivityId,
    visitActivity,
    fusionCount,
  }
}
