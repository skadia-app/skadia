import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useToast } from '@/lib/toast'
import { Pill } from '@/components/ui/Pill'
import { useQuery, useInfiniteQuery, useQueryClient, keepPreviousData } from '@tanstack/react-query'
import { useNavigate, useSearchParams, Link } from 'react-router-dom'
import { format } from 'date-fns'
import { fetchActivities, downloadActivitiesZip } from '@/api/activities'
import { fetchRecordingGroup, fetchRecordingGroups } from '@/api/recordingGroups'
import type { Activity } from '@/api/types'
import type { ExportFormat } from '@/api/activities'
import { apiDownload } from '@/api/client'
import { apiFetch } from '@/lib/auth'
import { triggerBlobDownload } from '@/lib/utils'
import { displayActivityTitle } from '@/lib/activityTitle'
import ActivityFilters, { paramsToFilters, filtersToParams, filtersToApiParams } from '@/components/ActivityFilters'
import type { ActivityFilterState } from '@/components/ActivityFilters'
import RecomputeModal from '@/components/RecomputeModal'
import ValueReviewBulkBar from '@/components/ValueReviewBulkBar'
import DeleteConfirmModal from '@/components/DeleteConfirmModal'
import SportConflictModal from '@/components/SportConflictModal'
import ActivityQuickEditModal from '@/components/activity/ActivityQuickEditModal'

import { ActivityContextMenu, type ContextMenuState } from './activities/ActivityContextMenu'
import { ActivityTable, type SortColumn, type RecordingGroupRows } from './activities/ActivityTable'
import { GroupModal } from './activities/GroupModal'
import { OpenTabsDialog, type OpenTabsItem } from './activities/OpenTabsDialog'
import { ZipDropdown } from './activities/ActivityExportMenus'

const PAGE_SIZES = [20, 50, 100] as const

// 0 = Infinite-Scroll-Modus
type PageSize = 20 | 50 | 100 | 0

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

export default function ActivitiesPage() {
  const { t, i18n } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const navigate = useNavigate()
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

  // Context menu state.
  const [contextMenu, setContextMenu] = useState<ContextMenuState | null>(null)

  // Multi-select state.
  const [selectedIds, setSelectedIds] = useState<Set<string>>(new Set())
  const [lastSelectedIdx, setLastSelectedIdx] = useState<number | null>(null)

  // Multisport-Expand-State
  const [expandedIds, setExpandedIds] = useState<Set<string>>(new Set())
  const [childrenMap, setChildrenMap] = useState<Record<string, Activity[]>>({})

  const toggleExpand = async (id: string) => {
    setExpandedIds(prev => {
      const next = new Set(prev)
      if (next.has(id)) {
        next.delete(id)
      } else {
        next.add(id)
      }
      return next
    })
    if (!childrenMap[id]) {
      const resp = await apiFetch(`/api/v1/activities/${id}/children`)
      if (resp.ok) {
        const json = (await resp.json()) as { children: Activity[] }
        setChildrenMap(prev => ({ ...prev, [id]: json.children ?? [] }))
      }
    }
  }

  // Recording-Group-Expand-State
  const [expandedGroupIds, setExpandedGroupIds] = useState<Set<string>>(new Set())
  const [groupMembersMap, setGroupMembersMap] = useState<Record<string, RecordingGroupRows>>({})

  const toggleGroupExpand = async (activityId: string, groupId: string) => {
    setExpandedGroupIds(prev => {
      const next = new Set(prev)
      if (next.has(activityId)) {
        next.delete(activityId)
      } else {
        next.add(activityId)
      }
      return next
    })
    if (!groupMembersMap[activityId]) {
      try {
        const group = await fetchRecordingGroup(groupId)
        setGroupMembersMap(prev => ({
          ...prev,
          [activityId]: { members: group.members ?? [], primaryActivityId: group.primary_activity_id ?? null },
        }))
      } catch {
        setGroupMembersMap(prev => ({ ...prev, [activityId]: { members: [], primaryActivityId: null, error: true } }))
      }
    }
  }

  // Modal-States
  const [conflictActivity, setConflictActivity] = useState<Activity | null>(null)
  const [quickEditActivity, setQuickEditActivity] = useState<Activity | null>(null)
  const [recentlySavedId, setRecentlySavedId] = useState<string | null>(null)
  const [recomputeIds, setRecomputeIds] = useState<string[] | null>(null)
  const [deleteIds, setDeleteIds] = useState<string[] | null>(null)
  const [deleteTitle, setDeleteTitle] = useState<string | null>(null)
  const [zipLoading, setZipLoading] = useState(false)
  const [openTabsItems, setOpenTabsItems] = useState<OpenTabsItem[] | null>(null)
  const [groupModalIds, setGroupModalIds] = useState<string[] | null>(null)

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

  // ── Multi-Select-Hilfsfunktionen ─────────────────────────────────────────
  function toggleSelect(id: string, idx: number, shiftKey: boolean) {
    setSelectedIds(prev => {
      const next = new Set(prev)
      if (shiftKey && lastSelectedIdx !== null && activities) {
        const from = Math.min(lastSelectedIdx, idx)
        const to = Math.max(lastSelectedIdx, idx)
        const rangeIds = activities.slice(from, to + 1).map(a => a.id)
        rangeIds.forEach(aid => next.add(aid))
      } else {
        if (next.has(id)) next.delete(id)
        else next.add(id)
      }
      return next
    })
    setLastSelectedIdx(idx)
  }

  function selectAll() {
    if (!activities) return
    setSelectedIds(new Set(activities.map(a => a.id)))
  }

  function clearSelection() {
    setSelectedIds(new Set())
    setLastSelectedIdx(null)
  }

  function notifySkipped(count: number) {
    if (count > 0) {
      addToast({ type: 'warning', title: t('activities.export.skippedWarning', { count }), duration: 0 })
    }
  }

  async function handleZipDownload(ids: string[], fmt: ExportFormat = 'original') {
    setZipLoading(true)
    try {
      if (ids.length === 1) {
        const act = activities.find(a => a.id === ids[0])
        if (act && act.sport_type !== 'multisport') {
          // Single non-multisport: direct download, no ZIP wrapper
          const extMap: Record<string, string> = { original: '', gpx: '.gpx', tcx: '.tcx', fit: '.fit', zip: '.zip' }
          const { blob, filename } = await apiDownload(`/activities/${ids[0]}/export?format=${fmt}`)
          triggerBlobDownload(blob, filename ?? `activity${extMap[fmt] ?? ''}`)
        } else {
          // Single multisport: ZIP of all child originals
          notifySkipped(await downloadActivitiesZip(ids, 'original'))
        }
      } else {
        // Multi-select: ZIP with chosen format
        notifySkipped(await downloadActivitiesZip(ids, fmt))
      }
    } catch (err) {
      console.error('Download failed', err)
    } finally {
      setZipLoading(false)
    }
  }

  // ── Cursors in sessionStorage speichern ──────────────────────────────────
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

  // ── Sortierung umschalten ────────────────────────────────────────────────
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

  // ── Paginierter Modus ────────────────────────────────────────────────────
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

  // ── Infinite-Scroll-Modus ────────────────────────────────────────────────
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

  // ── Navigation ───────────────────────────────────────────────────────────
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
  // The selection bar offers formats (with the original's own) only for one
  // selected activity; several download as one ZIP of their originals.
  const singleSelected = selectedIds.size === 1 ? activities.find(a => selectedIds.has(a.id)) : undefined

  const isLoading = isInfinite ? infiniteLoading : pageLoading
  const isFetching = isInfinite ? infiniteFetching : pageFetching
  const totalPages = total != null && pageSize > 0 ? Math.ceil(total / pageSize) : null
  const maxNavigablePage = cursors.length

  // Render. Only show the full-page loading indicator on the initial load.
  // During search/filter changes, keepPreviousData keeps existing rows visible.
  if (isLoading && activities.length === 0 && !isFetching) {
    return <div className="flex items-center justify-center h-64 text-neutral-400">{t('activities.page.loading')}</div>
  }

  return (
    <div>
      {/* Context menu */}
      {contextMenu && (
        <ActivityContextMenu
          state={contextMenu}
          originalFormat={activities.find(a => a.id === contextMenu.activityId)?.original_file_format}
          selectedIds={selectedIds}
          zipLoading={zipLoading}
          onClose={() => setContextMenu(null)}
          onRecompute={ids => setRecomputeIds(ids)}
          onDelete={(ids, title) => {
            setDeleteIds(ids)
            setDeleteTitle(title ?? null)
          }}
          onZip={handleZipDownload}
          onOpenTabs={items => setOpenTabsItems(items)}
          onQuickEdit={id => {
            const activity = activities.find(a => a.id === id)
            if (activity) setQuickEditActivity(activity)
          }}
          onGroup={ids => setGroupModalIds(ids)}
          onUngroup={async id => {
            await apiFetch(`/api/v1/activities/${id}/group`, { method: 'DELETE' })
            queryClient.invalidateQueries({ queryKey: ['activities'] })
          }}
        />
      )}

      {/* Modals */}
      {recomputeIds && (
        <RecomputeModal activityIds={recomputeIds} onClose={() => setRecomputeIds(null)} onSuccess={clearSelection} />
      )}
      {deleteIds && (
        <DeleteConfirmModal
          activityIds={deleteIds}
          activityTitle={deleteTitle}
          onClose={() => {
            setDeleteIds(null)
            setDeleteTitle(null)
          }}
          onDeleted={() => {
            clearSelection()
            queryClient.invalidateQueries({ queryKey: ['activities'] })
          }}
          hasChildren={
            deleteIds.length === 1 &&
            (() => {
              const act = activities.find(a => a.id === deleteIds[0])
              return !!(act && (act.sport_type === 'multisport' || (act.fusion_memberships?.length ?? 0) > 0))
            })()
          }
        />
      )}
      {openTabsItems && <OpenTabsDialog items={openTabsItems} onClose={() => setOpenTabsItems(null)} />}
      {groupModalIds && (
        <GroupModal
          activityIds={groupModalIds}
          onClose={() => setGroupModalIds(null)}
          onGrouped={parentId => {
            clearSelection()
            queryClient.invalidateQueries({ queryKey: ['activities'] })
            navigate(`/activities/${parentId}`)
          }}
        />
      )}
      {conflictActivity && (
        <SportConflictModal
          activity={conflictActivity}
          open={!!conflictActivity}
          onClose={() => setConflictActivity(null)}
          onResolved={() => {
            setConflictActivity(null)
            queryClient.invalidateQueries({ queryKey: ['activities'] })
          }}
        />
      )}
      {quickEditActivity && (
        <ActivityQuickEditModal
          activity={quickEditActivity}
          open={!!quickEditActivity}
          onClose={() => setQuickEditActivity(null)}
          onSaved={updated => {
            setRecentlySavedId(updated.id)
            setTimeout(() => setRecentlySavedId(current => (current === updated.id ? null : current)), 1600)
          }}
        />
      )}

      {/* Header */}
      <div className="flex items-center justify-between mb-4">
        <div className="flex items-center gap-3">
          <h1 className="text-2xl font-semibold text-neutral-900 dark:text-neutral-100">
            {t('activities.page.title')}
          </h1>
          {total != null && (
            <span className="text-sm text-neutral-400">
              {t('activities.page.total', { total: total.toLocaleString(i18n.language) })}
            </span>
          )}
          {fusionCount > 0 && (
            <Link to="/workshop/fusion">
              {/* active={false} (default): notification badge, not user selection.
                  Appearance is className-only, avoiding accent-border conflicts. */}
              <Pill
                as="span"
                size="sm"
                leftSlot={<span className="w-1.5 h-1.5 rounded-full bg-orange-500 inline-block" />}
                className="bg-orange-100 text-orange-700 hover:bg-orange-200 dark:bg-orange-900/30 dark:text-orange-400 dark:hover:bg-orange-900/50 transition-colors"
              >
                {t('activities.page.fusionCandidates', { count: fusionCount })}
              </Pill>
            </Link>
          )}
        </div>

        <div className="flex items-center gap-4">
          <Link
            to="/workouts"
            className="text-xs text-neutral-400 dark:text-neutral-500 hover:text-neutral-600 dark:hover:text-neutral-300 transition-colors"
          >
            {t('activities.page.workouts')}
          </Link>
          {/* Search (server-side, debounced) */}
          <div className="relative">
            {isFetching && activities.length > 0 ? (
              <svg
                className="absolute left-2.5 top-1/2 -translate-y-1/2 w-3.5 h-3.5 text-neutral-400 pointer-events-none animate-spin"
                fill="none"
                viewBox="0 0 24 24"
              >
                <circle className="opacity-25" cx="12" cy="12" r="10" stroke="currentColor" strokeWidth="3" />
                <path className="opacity-75" fill="currentColor" d="M4 12a8 8 0 018-8v4a4 4 0 00-4 4H4z" />
              </svg>
            ) : (
              <svg
                className="absolute left-2.5 top-1/2 -translate-y-1/2 w-3.5 h-3.5 text-neutral-400 pointer-events-none"
                fill="none"
                viewBox="0 0 24 24"
                stroke="currentColor"
                strokeWidth={2}
              >
                <path
                  strokeLinecap="round"
                  strokeLinejoin="round"
                  d="M21 21l-4.35-4.35M11 19a8 8 0 100-16 8 8 0 000 16z"
                />
              </svg>
            )}
            <input
              type="text"
              value={searchInput}
              onChange={e => handleSearchChange(e.target.value)}
              placeholder={t('activities.search.placeholder')}
              className="border border-neutral-200 dark:border-neutral-700 rounded px-2 py-1 pl-8 text-xs w-48
                         bg-white dark:bg-neutral-900 text-neutral-800 dark:text-neutral-200
                         placeholder:text-neutral-400 dark:placeholder:text-neutral-600
                         focus:outline-none focus:ring-1 focus:ring-neutral-400"
            />
            {searchInput && (
              <button
                onClick={() => handleSearchChange('')}
                className="absolute right-2 top-1/2 -translate-y-1/2 text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-300 cursor-pointer transition-colors text-xs"
              >
                &times;
              </button>
            )}
          </div>

          {/* Activity Filters */}
          <ActivityFilters filters={filters} onChange={setFilters} />

          {/* Date jump, only while sorting by date. */}
          <div className="flex items-center gap-2 text-sm text-neutral-500 dark:text-neutral-400">
            <label htmlFor="jump-date" className={`whitespace-nowrap${!isDateJumpEnabled ? ' opacity-40' : ''}`}>
              {t('activities.dateJump.label')}
            </label>
            <input
              id="jump-date"
              type="date"
              value={jumpDate}
              max={format(new Date(), 'yyyy-MM-dd')}
              disabled={!isDateJumpEnabled}
              onChange={e => handleJumpDateChange(e.target.value)}
              className={`border border-neutral-200 dark:border-neutral-700 rounded px-2 py-1 text-xs
                         bg-white dark:bg-neutral-900 text-neutral-800 dark:text-neutral-200
                         focus:outline-none focus:ring-1 focus:ring-neutral-400
                         ${!isDateJumpEnabled ? 'opacity-40 cursor-not-allowed' : ''}`}
            />
            {jumpDate && isDateJumpEnabled && (
              <button
                onClick={resetDateJump}
                title={t('activities.dateJump.reset')}
                className="cursor-pointer text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-300 transition-colors text-xs"
              >
                &times;
              </button>
            )}
          </div>

          {/* Page size selection. */}
          <div className="flex items-center gap-2 text-sm text-neutral-500 dark:text-neutral-400">
            <span>{t('activities.pageSize.show')}</span>
            <div className="flex rounded-lg overflow-hidden border border-neutral-200 dark:border-neutral-700 text-xs">
              {PAGE_SIZES.map(size => (
                <button
                  key={size}
                  onClick={() => onPageSizeChange(size)}
                  className={
                    size === pageSize
                      ? 'px-3 py-1.5 bg-neutral-900 dark:bg-neutral-100 text-white dark:text-neutral-900 font-medium cursor-pointer'
                      : 'px-3 py-1.5 hover:bg-neutral-100 dark:hover:bg-neutral-800 text-neutral-600 dark:text-neutral-300 cursor-pointer transition-colors'
                  }
                >
                  {size}
                </button>
              ))}
              <button
                onClick={() => onPageSizeChange(0)}
                title={t('activities.pageSize.infinite')}
                className={
                  isInfinite
                    ? 'px-3 py-1.5 bg-neutral-900 dark:bg-neutral-100 text-white dark:text-neutral-900 font-medium cursor-pointer'
                    : 'px-3 py-1.5 hover:bg-neutral-100 dark:hover:bg-neutral-800 text-neutral-600 dark:text-neutral-300 cursor-pointer transition-colors'
                }
              >
                ∞
              </button>
            </div>
            {!isInfinite && <span>{t('activities.pageSize.perPage')}</span>}
          </div>
        </div>
      </div>

      <ActivityTable
        activities={activities}
        sortBy={sortBy}
        sortIndicator={sortIndicator}
        toggleSort={toggleSort}
        selectedIds={selectedIds}
        selectAll={selectAll}
        clearSelection={clearSelection}
        toggleSelect={toggleSelect}
        jumpDate={jumpDate}
        recentlySavedId={recentlySavedId}
        lastActivityId={lastActivityId}
        expandedIds={expandedIds}
        childrenMap={childrenMap}
        toggleExpand={toggleExpand}
        expandedGroupIds={expandedGroupIds}
        groupMembersMap={groupMembersMap}
        toggleGroupExpand={toggleGroupExpand}
        onVisitActivity={id => {
          saveLastActivity(id)
          setLastActivityId(id)
        }}
        onOpenMenu={setContextMenu}
        onQuickEdit={setQuickEditActivity}
        onConflictClick={setConflictActivity}
      />

      {/* Infinite-scroll sentinel. */}
      {isInfinite && (
        <div ref={sentinelRef} className="flex justify-center py-6">
          {isFetchingNextPage && (
            <span className="text-sm text-neutral-400">{t('activities.infiniteScroll.loadingMore')}</span>
          )}
          {!hasNextPage && activities.length > 0 && (
            <span className="text-sm text-neutral-400">
              {t('activities.infiniteScroll.allLoaded', { total: total?.toLocaleString(i18n.language) })}
            </span>
          )}
        </div>
      )}

      {/* Value check decisions for every open entry; only with the open-review
          filter and without a selection (with one they join the selection bar). */}
      {filters.valueReviewOpen && selectedIds.size === 0 && <ValueReviewBulkBar selectedIds={[]} />}

      {/* Bulk action bar. */}
      {selectedIds.size > 0 && (
        <div
          className={`sticky bottom-0 z-20 bg-white dark:bg-neutral-900 border-t border-neutral-200 dark:border-neutral-800 px-4 py-3 flex items-center gap-3 shadow-[0_-4px_12px_rgba(0,0,0,0.08)]${filters.valueReviewOpen ? ' flex-wrap' : ''}`}
        >
          <span className="text-sm font-medium text-neutral-700 dark:text-neutral-300 mr-auto">
            {t('activities.selectionBar.selected', { count: selectedIds.size })}
          </span>
          <button
            onClick={clearSelection}
            className="text-xs text-neutral-500 hover:text-neutral-700 dark:hover:text-neutral-300 cursor-pointer"
          >
            {t('activities.selectionBar.clear')}
          </button>
          <button
            onClick={() => {
              const actMap = new Map(activities.map(a => [a.id, displayActivityTitle(a, a.id)]))
              setOpenTabsItems([...selectedIds].map(id => ({ id, title: actMap.get(id) ?? null })))
            }}
            className="text-xs px-3 py-1.5 rounded-lg border border-neutral-200 dark:border-neutral-700 hover:bg-neutral-50 dark:hover:bg-neutral-800 cursor-pointer"
          >
            {t('activities.selectionBar.openAll')}
          </button>
          {selectedIds.size >= 2 && selectedIds.size <= 3 && (
            <button
              onClick={() => navigate(`/activities/compare?ids=${[...selectedIds].join(',')}`)}
              className="text-xs px-3 py-1.5 rounded-lg border border-accent-DEFAULT text-accent-DEFAULT hover:bg-accent-100 dark:hover:bg-accent-DEFAULT/15 cursor-pointer font-medium"
            >
              {t('activities.selectionBar.compare')}
            </button>
          )}
          <ZipDropdown
            ids={[...selectedIds]}
            originalFormat={singleSelected?.original_file_format}
            loading={zipLoading}
            onDownload={handleZipDownload}
            showFormats={!!singleSelected && singleSelected.sport_type !== 'multisport'}
          />
          <button
            onClick={() => setGroupModalIds([...selectedIds])}
            className="text-xs px-3 py-1.5 rounded-lg border border-neutral-200 dark:border-neutral-700 hover:bg-neutral-50 dark:hover:bg-neutral-800 cursor-pointer"
          >
            {t('activities.selectionBar.group')}
          </button>
          <button
            onClick={() => setRecomputeIds([...selectedIds])}
            className="text-xs px-3 py-1.5 rounded-lg border border-neutral-200 dark:border-neutral-700 hover:bg-neutral-50 dark:hover:bg-neutral-800 cursor-pointer"
          >
            {t('activities.selectionBar.recompute')}
          </button>
          <button
            onClick={() => setDeleteIds([...selectedIds])}
            className="text-xs px-3 py-1.5 rounded-lg bg-red-600 hover:bg-red-700 text-white font-medium cursor-pointer flex items-center gap-1.5"
          >
            <svg className="w-3.5 h-3.5" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2}>
              <path
                strokeLinecap="round"
                strokeLinejoin="round"
                d="M19 7l-.867 12.142A2 2 0 0116.138 21H7.862a2 2 0 01-1.995-1.858L5 7m5 4v6m4-6v6m1-10V4a1 1 0 00-1-1h-4a1 1 0 00-1 1v3M4 7h16"
              />
            </svg>
            {t('activities.selectionBar.delete')}
          </button>
          {filters.valueReviewOpen && (
            <ValueReviewBulkBar embedded selectedIds={[...selectedIds]} onDone={clearSelection} />
          )}
        </div>
      )}

      {/* Pagination in paginated mode only. */}
      {!isInfinite && (
        <div className="flex items-center justify-between mt-4 gap-4">
          <button
            onClick={() => goToPage(pageIndex - 1)}
            disabled={isJumping || pageIndex === 0}
            className="px-4 py-2 text-sm rounded-lg border border-neutral-200 dark:border-neutral-700
                       text-neutral-600 dark:text-neutral-300
                       hover:bg-neutral-50 dark:hover:bg-neutral-800
                       disabled:opacity-30 disabled:cursor-not-allowed cursor-pointer transition-colors"
          >
            ← {t('activities.pagination.previous')}
          </button>

          <div className="flex items-center gap-1.5 text-sm text-neutral-500 dark:text-neutral-400 whitespace-nowrap">
            <span>{t('activities.pagination.page')}</span>
            <input
              type="number"
              min={1}
              max={maxNavigablePage}
              value={pageInput}
              disabled={isJumping}
              onChange={e => setPageInput(e.target.value)}
              onBlur={e => submitPageInput(e.target.value)}
              onKeyDown={e => {
                if (e.key === 'Enter') submitPageInput(pageInput)
              }}
              className="w-12 text-center border border-neutral-200 dark:border-neutral-700
                         rounded px-1 py-0.5 text-sm
                         bg-white dark:bg-neutral-900
                         text-neutral-800 dark:text-neutral-200
                         focus:outline-none focus:ring-1 focus:ring-neutral-400
                         disabled:opacity-40 disabled:cursor-not-allowed"
            />
            {totalPages != null && (
              <span className="text-neutral-400 dark:text-neutral-600">
                {t('activities.pagination.of', { total: totalPages })}
              </span>
            )}
          </div>

          {isJumping && <span className="text-xs text-neutral-400 px-2">{t('common.loading')}</span>}

          <button
            onClick={() => goToPage(pageIndex + 1)}
            disabled={isJumping || (pageData?.next_cursor == null && pageIndex + 1 >= cursors.length)}
            className="px-4 py-2 text-sm rounded-lg border border-neutral-200 dark:border-neutral-700
                       text-neutral-600 dark:text-neutral-300
                       hover:bg-neutral-50 dark:hover:bg-neutral-800
                       disabled:opacity-30 disabled:cursor-not-allowed cursor-pointer transition-colors"
          >
            {t('activities.pagination.next')} →
          </button>
        </div>
      )}
    </div>
  )
}
