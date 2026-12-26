import { useState, useMemo, useCallback, useRef, useEffect } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router-dom'
import { useInfiniteQuery, useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import {
  fetchSegments,
  fetchSegmentLeaderboard,
  deleteSegment,
  deleteSegments,
  recomputeSegment,
  exportSegments,
  isImportedLift,
  type Segment,
  type SegmentLeaderboardQuery,
} from '@/api/segments'
import { getMe } from '@/api/auth'
import { useModal } from '@/lib/modal'
import { useToast } from '@/lib/toast'
import { useActiveJobs } from '@/lib/useActiveJobs'
import { segmentGroupColor } from '@/lib/sportGroupColors'
import { useGlobalSportSettings } from '@/lib/globalSportSettings'
import { useCapabilities } from '@/hooks/useCapabilities'
import { featureAvailable } from '@/lib/deploymentCapabilities'
import { fmtDuration, fmtDateNumeric } from '@/lib/format'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { triggerBlobDownload } from '@/lib/utils'
import SegmentEditorModal from '@/components/SegmentEditorModal'
import SegmentEditModal from '@/components/SegmentEditModal'
import DifficultyBadge from '@/components/DifficultyBadge'
import { EyeOff, Lock, Trash2, FilterX, ChevronDown, ChevronUp, Users } from 'lucide-react'
import {
  SAC_SCALE_OPTIONS,
  MTB_SCALE_OPTIONS,
  SEGMENT_TYPES,
  SURFACE_DROPDOWN_OPTIONS,
} from '@/components/segment-editor/constants'
import { Pill } from '@/components/ui/Pill'
import { isSupportedLanguage, localeForLanguage, FALLBACK_LANGUAGE } from '@/i18n/languages'

const SPORT_GROUP_ICONS: Record<string, string> = {
  bike: 'M12 2C6.48 2 2 6.48 2 12s4.48 10 10 10 10-4.48 10-10S17.52 2 12 2z',
  foot: 'M13.5 5.5c1.1 0 2-.9 2-2s-.9-2-2-2-2 .9-2 2 .9 2 2 2z',
  swim: 'M12 2C6.48 2 2 6.48 2 12s4.48 10 10 10 10-4.48 10-10S17.52 2 12 2z',
  ski: 'M12 2C6.48 2 2 6.48 2 12s4.48 10 10 10 10-4.48 10-10S17.52 2 12 2z',
  paddle: 'M12 2C6.48 2 2 6.48 2 12s4.48 10 10 10 10-4.48 10-10S17.52 2 12 2z',
  generic: 'M12 2C6.48 2 2 6.48 2 12s4.48 10 10 10 10-4.48 10-10S17.52 2 12 2z',
}

const SPORT_GROUP_COLORS: Record<string, string> = {
  bike: 'text-accent-DEFAULT',
  foot: 'text-green-500',
  swim: 'text-cyan-500',
  ski: 'text-blue-500',
  paddle: 'text-blue-400',
  generic: 'text-neutral-500',
}

const SPORT_GROUPS = ['bike', 'foot', 'swim', 'ski', 'paddle', 'generic'] as const
const DEFAULT_SEGMENT_TYPES: readonly string[] = SEGMENT_TYPES.filter(type => type !== 'lift')
const SURFACE_LABELS = new Set(SURFACE_DROPDOWN_OPTIONS)

// Canonical list of visibility-filter values. Used both for iteration in the
// checkbox render and the Set-based toggle handler — single source of truth.
const VISIBILITY_ALL = ['public', 'private', 'shared'] as const
const ELEVATION_KIND_ALL = ['flat', 'hilly', 'uphill', 'downhill'] as const
type ElevationKind = (typeof ELEVATION_KIND_ALL)[number]

export function shouldFetchNextSegmentPage({
  isIntersecting,
  hasNextPage,
  isFetchingNextPage,
}: {
  isIntersecting: boolean
  hasNextPage: boolean
  isFetchingNextPage: boolean
}): boolean {
  return isIntersecting && hasNextPage && !isFetchingNextPage
}

/** Kinds the list shows without a choice. A zone can hide a segment of any kind, so that filter starts with all. */
function defaultSegmentTypes(params: URLSearchParams): readonly string[] {
  return params.get('zone_hidden') === 'true' ? SEGMENT_TYPES : DEFAULT_SEGMENT_TYPES
}

/** Adds the kind of a new segment to the type filter, so that the list shows it. Other filters stay. */
function includeSegmentKind(params: URLSearchParams, segment: Segment): URLSearchParams {
  const next = new URLSearchParams(params)
  if (segment.course_kind === 'checkpoint_sequence') {
    next.set('checkpoint_courses', 'true')
    return next
  }
  const types = next.get('segment_types')?.split(',').filter(Boolean) ?? defaultSegmentTypes(next)
  if (!types.includes(segment.segment_type)) next.set('segment_types', [...types, segment.segment_type].join(','))
  return next
}

/** Tells at the name of a segment who can see it. Public segments have no icon. */
function VisibilityIcon({ segment }: { segment: Pick<Segment, 'visibility' | 'zone_hidden_at'> }) {
  const { t } = useTranslation()
  if (segment.zone_hidden_at) {
    const label = t('segmentsList.cards.zoneHidden')
    return (
      <span title={label} className="flex-shrink-0">
        <EyeOff role="img" aria-label={label} className="w-3.5 h-3.5 text-amber-600 dark:text-amber-400" />
      </span>
    )
  }
  if (segment.visibility === 'private') return <Lock className="w-3.5 h-3.5 text-neutral-400 flex-shrink-0" />
  if (segment.visibility === 'shared') return <Users className="w-3.5 h-3.5 text-neutral-400 flex-shrink-0" />
  return null
}

export default function SegmentsPage() {
  const [searchParams, setSearchParams] = useSearchParams()
  const { t, i18n } = useTranslation()
  const { formatDistance, formatElevation } = useUnitFormatters()
  const dateLocale = localeForLanguage(isSupportedLanguage(i18n.language) ? i18n.language : FALLBACK_LANGUAGE)

  const sportGroup = searchParams.get('sport_group') ?? ''
  const segmentTypesParam = searchParams.get('segment_types')
  const zoneHidden = searchParams.get('zone_hidden') === 'true'
  const terrainFilter = useMemo(
    () => segmentTypesParam?.split(',').filter(Boolean) ?? [...defaultSegmentTypes(searchParams)],
    [segmentTypesParam, zoneHidden],
  )
  const includeCheckpointCourses = (searchParams.get('checkpoint_courses') ?? String(zoneHidden)) === 'true'
  const showAllSegments = searchParams.get('show_all_segments') === 'true'
  const search = searchParams.get('search') ?? ''
  // B3: Stable array references via useMemo — without this, every render creates a new
  // array instance which causes filterParams memo to recompute and triggers unnecessary
  // fetches even when the URL hasn't changed (#6).
  const sacFilter = useMemo(
    () => searchParams.get('sac_scale')?.split(',').filter(Boolean) ?? [],
    [searchParams.get('sac_scale')],
  )
  const mtbFilter = useMemo(
    () => searchParams.get('mtb_scale')?.split(',').filter(Boolean) ?? [],
    [searchParams.get('mtb_scale')],
  )
  const surfaceFilter = useMemo(
    () => searchParams.get('surface')?.split(',').filter(Boolean) ?? [],
    [searchParams.get('surface')],
  )
  const visibilityFilter = useMemo(
    () => searchParams.get('visibility')?.split(',').filter(Boolean) ?? [],
    [searchParams.get('visibility')],
  )
  const elevationKind = ELEVATION_KIND_ALL.includes(searchParams.get('elevation_kind') as ElevationKind)
    ? (searchParams.get('elevation_kind') as ElevationKind)
    : ''
  const difficultyMatch = (searchParams.get('difficulty_match') ?? 'all') as 'any' | 'all'

  const [showAdvanced, setShowAdvanced] = useState(
    () =>
      sacFilter.length > 0 ||
      mtbFilter.length > 0 ||
      surfaceFilter.length > 0 ||
      visibilityFilter.length > 0 ||
      zoneHidden ||
      !!elevationKind,
  )

  // Functional-form update avoids stale-closure races: two setFilter calls in
  // the same React tick (e.g. segType change clearing dependent filters)
  // both read the current URL state at fire time instead of a captured snapshot.
  // Same pattern as handleSearchChange below.
  const setFilter = (key: string, value: string | string[] | null) => {
    const strValue = Array.isArray(value) ? value.join(',') : value
    setSearchParams(
      prev => {
        const next = new URLSearchParams(prev)
        if (strValue) next.set(key, strValue)
        else next.delete(key)
        return next
      },
      { replace: true },
    )
  }
  const setZoneHiddenFilter = (on: boolean) => {
    setSearchParams(
      prev => {
        const next = new URLSearchParams(prev)
        // Kinds and visibility start over: a hidden segment is always private.
        for (const key of ['segment_types', 'checkpoint_courses', 'visibility', 'zone_hidden']) next.delete(key)
        if (on) next.set('zone_hidden', 'true')
        return next
      },
      { replace: true },
    )
  }
  const setSegmentTypesFilter = (nextTypes: string[]) => {
    setSearchParams(
      prev => {
        const next = new URLSearchParams(prev)
        next.set('segment_types', nextTypes.join(','))
        if (!nextTypes.includes('lift')) next.delete('show_lifts')
        return next
      },
      { replace: true },
    )
  }

  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const { openModal } = useModal()
  const { addToast } = useToast()
  const { isJobActiveForEntity } = useActiveJobs()
  const { hideUnused, getSportColor } = useGlobalSportSettings()
  const { data: capabilities } = useCapabilities()
  const [localPendingIds, setLocalPendingIds] = useState<Set<string>>(new Set())
  const [searchInput, setSearchInput] = useState(search)
  const [editorMode, setEditorMode] = useState<'draw' | 'checkpoint' | null>(null)
  const [editingSegment, setEditingSegment] = useState<Segment | null>(null)
  const [selectedIds, setSelectedIds] = useState<Set<string>>(new Set())
  const [selectionMode, setSelectionMode] = useState(false)
  const [confirmBulkDelete, setConfirmBulkDelete] = useState(false)
  const [selectedSegmentId, setSelectedSegmentId] = useState<string | null>(null)

  const { data: me } = useQuery({
    queryKey: ['me'],
    queryFn: getMe,
    staleTime: 60_000,
  })

  // Fetch all sport groups for hideUnused filtering
  const { data: allGroupsData } = useQuery({
    queryKey: ['segments', 'all-groups'],
    queryFn: () => fetchSegments({ segment_types: SEGMENT_TYPES.join(','), limit: 500 }),
    enabled: hideUnused,
    staleTime: 60_000,
  })
  const usedSportGroups = useMemo<Set<string>>(() => {
    if (!allGroupsData) return new Set(SPORT_GROUPS)
    return new Set(allGroupsData.segments.map(s => s.sport_group))
  }, [allGroupsData])
  const visibleSportGroups = useMemo(() => {
    if (!hideUnused || !allGroupsData) return SPORT_GROUPS
    return SPORT_GROUPS.filter(key => usedSportGroups.has(key))
  }, [hideUnused, allGroupsData, usedSportGroups])

  const sportGroupLabel = useCallback(
    (key: string) =>
      SPORT_GROUPS.includes(key as (typeof SPORT_GROUPS)[number])
        ? t(`segmentDetail.sportGroups.${key}`)
        : t('segmentDetail.sportGroups.unknown'),
    [t],
  )
  const segmentTypeLabel = useCallback(
    (key: string) =>
      SEGMENT_TYPES.includes(key as (typeof SEGMENT_TYPES)[number])
        ? t(`segmentDetail.types.${key}`)
        : t('segmentDetail.types.unknown'),
    [t],
  )
  const surfaceLabel = useCallback(
    (value: string) =>
      SURFACE_LABELS.has(value) ? t(`segmentsList.surfaces.${value}`) : t('segmentsList.surfaces.unknown'),
    [t],
  )

  // Debounced search — uses functional setSearchParams to avoid stale-closure on
  // `searchParams`: if a filter change happens while the 300ms debounce is pending,
  // the captured searchParams would overwrite that change on fire. Functional form
  // reads current state at fire time. Timer cleaned on unmount.
  const searchTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const handleSearchChange = useCallback(
    (value: string) => {
      setSearchInput(value)
      if (searchTimerRef.current) clearTimeout(searchTimerRef.current)
      searchTimerRef.current = setTimeout(() => {
        searchTimerRef.current = null
        setSearchParams(
          prev => {
            const next = new URLSearchParams(prev)
            if (value) next.set('search', value)
            else next.delete('search')
            return next
          },
          { replace: true },
        )
      }, 300)
    },
    [setSearchParams],
  )
  useEffect(
    () => () => {
      if (searchTimerRef.current) clearTimeout(searchTimerRef.current)
    },
    [],
  )
  // A link to this page can change the address while the page is open. What is
  // being typed comes first.
  useEffect(() => {
    if (!searchTimerRef.current) setSearchInput(search)
  }, [search])
  useEffect(() => {
    if (zoneHidden) setShowAdvanced(true)
  }, [zoneHidden])

  const hasExplicitEmptySegmentTypes =
    segmentTypesParam !== null && terrainFilter.length === 0 && !includeCheckpointCourses
  const includeLineCourses = !(segmentTypesParam !== null && terrainFilter.length === 0)
  const filterParams = useMemo(
    () => ({
      sport_group: sportGroup || undefined,
      search: search || undefined,
      segment_types: includeLineCourses ? terrainFilter.join(',') : undefined,
      ridden_or_own: !showAllSegments ? true : undefined,
      sac_scale: sacFilter.length > 0 ? sacFilter.join(',') : undefined,
      mtb_scale: mtbFilter.length > 0 ? mtbFilter.join(',') : undefined,
      surface: surfaceFilter.length > 0 ? surfaceFilter.join(',') : undefined,
      elevation_kind: elevationKind || undefined,
      visibility: visibilityFilter.length > 0 ? visibilityFilter.join(',') : undefined,
      zone_hidden: zoneHidden || undefined,
      difficulty_match:
        (sacFilter.length > 0 || mtbFilter.length > 0) && difficultyMatch === 'any' ? ('any' as const) : undefined,
      ...(includeCheckpointCourses && includeLineCourses
        ? { course_kinds: ['line' as const, 'checkpoint_sequence' as const] }
        : {}),
      ...(includeCheckpointCourses && !includeLineCourses ? { course_kind: 'checkpoint_sequence' as const } : {}),
    }),
    [
      sportGroup,
      search,
      includeLineCourses,
      includeCheckpointCourses,
      terrainFilter,
      showAllSegments,
      sacFilter,
      mtbFilter,
      surfaceFilter,
      elevationKind,
      visibilityFilter,
      zoneHidden,
      difficultyMatch,
    ],
  )

  const { data, fetchNextPage, hasNextPage, isFetchingNextPage, isLoading, isError, refetch } = useInfiniteQuery({
    queryKey: ['segments', filterParams],
    queryFn: ({ pageParam }) => fetchSegments({ ...filterParams, cursor: pageParam, limit: 50 }),
    getNextPageParam: lastPage => (lastPage.has_more ? lastPage.next_cursor : undefined),
    initialPageParam: undefined as string | undefined,
    enabled: !hasExplicitEmptySegmentTypes,
  })

  const segments = useMemo(() => data?.pages.flatMap(p => p.segments) ?? [], [data])
  const segmentRecomputeAvailable = featureAvailable(capabilities, 'segment_recompute')
  const fullSegmentEnrichmentAvailable = featureAvailable(capabilities, 'segment_enrichment_suggest')
  const hasHistoricalDifficulty = segments.some(
    segment =>
      !!segment.segment_type_meta?.sac_scale ||
      !!segment.segment_type_meta?.mtb_scale ||
      !!segment.segment_type_meta?.difficulty_color,
  )
  const hasHistoricalSurface = segments.some(segment => !!segment.segment_type_meta?.surface)
  const showDifficultyFilters =
    fullSegmentEnrichmentAvailable || hasHistoricalDifficulty || sacFilter.length > 0 || mtbFilter.length > 0
  const showSurfaceFilters = fullSegmentEnrichmentAvailable || hasHistoricalSurface || surfaceFilter.length > 0

  // Keep old lift-only URLs meaningful after the global all-segments toggle replaced
  // show_lifts. Only lift-scoped old links become show_all_segments=true.
  useEffect(() => {
    const legacyShowLifts = searchParams.get('show_lifts')
    if (legacyShowLifts !== null) {
      const next = new URLSearchParams(searchParams)
      const legacySegmentTypes = next.get('segment_types')?.split(',').filter(Boolean) ?? DEFAULT_SEGMENT_TYPES
      if (legacyShowLifts === 'true' && legacySegmentTypes.includes('lift') && next.get('show_all_segments') === null) {
        next.set('show_all_segments', 'true')
      }
      next.delete('show_lifts')
      setSearchParams(next, { replace: true })
    }
  }, [searchParams])

  // A3: difficulty_match toggle is only meaningful when BOTH SAC and MTB filters are active.
  // When the user unchecks one group (falling below 2 active groups), the param must be
  // cleared so the URL does not persist a toggle state that has no effect (#9).
  useEffect(() => {
    const bothActive = sacFilter.length > 0 && mtbFilter.length > 0
    if (!bothActive && searchParams.get('difficulty_match') !== null) {
      const next = new URLSearchParams(searchParams)
      next.delete('difficulty_match')
      setSearchParams(next, { replace: true })
    }
  }, [sacFilter.length, mtbFilter.length])

  const sentinelRef = useRef<HTMLDivElement>(null)

  useEffect(() => {
    const el = sentinelRef.current
    if (!el || !hasNextPage) return
    const observer = new IntersectionObserver(
      ([entry]) => {
        if (
          shouldFetchNextSegmentPage({
            isIntersecting: entry.isIntersecting,
            hasNextPage: !!hasNextPage,
            isFetchingNextPage,
          })
        ) {
          fetchNextPage()
        }
      },
      { rootMargin: '600px 0px' },
    )
    observer.observe(el)
    return () => observer.disconnect()
  }, [fetchNextPage, hasNextPage, isFetchingNextPage])

  const deleteMut = useMutation({
    mutationFn: deleteSegment,
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['segments'] })
    },
  })

  const recomputeMut = useMutation({
    mutationFn: recomputeSegment,
    onMutate: segmentId => {
      setLocalPendingIds(prev => new Set(prev).add(segmentId))
      queryClient.invalidateQueries({ queryKey: ['active-jobs'] })
    },
    onSuccess: (_data, segmentId) => {
      setTimeout(() => queryClient.invalidateQueries({ queryKey: ['segments'] }), 3000)
      setTimeout(() => {
        setLocalPendingIds(prev => {
          const s = new Set(prev)
          s.delete(segmentId)
          return s
        })
      }, 10000)
    },
    onError: (_err, segmentId) => {
      setLocalPendingIds(prev => {
        const s = new Set(prev)
        s.delete(segmentId)
        return s
      })
    },
  })

  const toggleSelect = (id: string) => {
    setSelectedIds(prev => {
      const next = new Set(prev)
      next.has(id) ? next.delete(id) : next.add(id)
      return next
    })
  }

  const bulkDeleteMut = useMutation({
    mutationFn: () => deleteSegments([...selectedIds]),
    onSuccess: ({ deleted }) => {
      addToast({ type: 'success', title: t('segmentsList.toasts.deleted', { count: deleted }) })
      setSelectedIds(new Set())
      setSelectionMode(false)
      setConfirmBulkDelete(false)
      queryClient.invalidateQueries({ queryKey: ['segments'] })
    },
    onError: () => {
      addToast({
        type: 'error',
        title: t('segmentsList.toasts.deleteFailedTitle'),
        message: t('segmentsList.toasts.deleteFailedMessage'),
        duration: 0,
      })
      setConfirmBulkDelete(false)
    },
  })

  const handleBulkExport = async (format: 'gpx' | 'geojson') => {
    try {
      const result = await exportSegments([...selectedIds], format)
      triggerBlobDownload(result.blob, result.filename ?? 'segments.zip')
    } catch {
      addToast({
        type: 'error',
        title: t('segmentsList.toasts.exportFailedTitle'),
        message: t('segmentsList.toasts.exportFailedMessage'),
        duration: 0,
      })
    }
  }

  const handleDelete = (e: React.MouseEvent, id: string) => {
    e.stopPropagation()
    openModal({
      title: t('segmentDetail.modals.deleteTitle'),
      message: t('segmentDetail.modals.deleteMessage'),
      buttons: [
        { label: t('common.cancel'), variant: 'default', onClick: () => {} },
        { label: t('common.delete'), variant: 'destructive', onClick: () => deleteMut.mutate(id) },
      ],
    })
  }

  const handleRecompute = (e: React.MouseEvent, id: string) => {
    e.stopPropagation()
    recomputeMut.mutate(id)
  }

  function isSegmentRecomputing(segId: string): boolean {
    return (
      (recomputeMut.isPending && recomputeMut.variables === segId) ||
      localPendingIds.has(segId) ||
      isJobActiveForEntity(segId)
    )
  }

  if (isLoading) {
    return <div className="flex items-center justify-center h-64 text-neutral-400">{t('segmentsList.loading')}</div>
  }

  // Error state keeps a reset button for back-navigation.
  if (isError) {
    return (
      <div className="flex flex-col items-center justify-center h-64 gap-3 text-neutral-400">
        <p className="text-sm">{t('segmentsList.loadError')}</p>
        <div className="flex items-center gap-2">
          <button
            onClick={() => refetch()}
            className="px-3 py-1.5 text-xs rounded-lg border border-neutral-200 dark:border-neutral-700 text-neutral-600 dark:text-neutral-400 hover:bg-neutral-50 dark:hover:bg-neutral-800 cursor-pointer transition-colors"
          >
            {t('common.retry')}
          </button>
          <button
            onClick={() => {
              setSearchParams(new URLSearchParams(), { replace: true })
              setSearchInput('')
            }}
            className="px-3 py-1.5 text-xs rounded-lg border border-neutral-200 dark:border-neutral-700 text-neutral-600 dark:text-neutral-400 hover:bg-neutral-50 dark:hover:bg-neutral-800 cursor-pointer transition-colors"
          >
            {t('segmentsList.filters.reset')}
          </button>
        </div>
      </div>
    )
  }

  const activeFilterCount =
    sacFilter.length +
    mtbFilter.length +
    surfaceFilter.length +
    (elevationKind ? 1 : 0) +
    (visibilityFilter.length === 1 ? 1 : 0) +
    (zoneHidden ? 1 : 0) +
    (includeCheckpointCourses !== zoneHidden ? 1 : 0)
  const riddenOrOwnEmpty = segments.length === 0 && !showAllSegments && !zoneHidden && !hasExplicitEmptySegmentTypes

  return (
    <div>
      <div className="flex flex-wrap items-center justify-between gap-3 mb-6">
        <h1 className="text-2xl font-semibold text-neutral-900 dark:text-neutral-100">{t('navigation.segments')}</h1>
        <div className="flex flex-wrap items-center gap-2">
          {/* Map is secondary, drawing is primary, selection mode is a toggle. */}
          <Link
            to="/map"
            state={{ activateSegmentsOverlay: true }}
            className="flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium rounded-lg border border-neutral-200 dark:border-neutral-700 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800 transition-colors"
          >
            {t('segmentDetail.actions.openMap')}
          </Link>
          <button
            onClick={() => setEditorMode('draw')}
            className="flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium rounded-lg bg-accent-DEFAULT text-white hover:bg-accent-600 cursor-pointer transition-colors"
          >
            {t('segmentsList.actions.drawSegment')}
          </button>
          <button
            onClick={() => setEditorMode('checkpoint')}
            className="flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium rounded-lg border border-neutral-200 dark:border-neutral-700 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800 cursor-pointer transition-colors"
          >
            {t('segmentsList.actions.checkpoints')}
          </button>
          <button
            onClick={() => {
              setSelectionMode(m => !m)
              setSelectedIds(new Set())
            }}
            className={`flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium rounded-lg border cursor-pointer transition-colors ${selectionMode ? 'border-accent-DEFAULT bg-accent-DEFAULT/10 dark:bg-accent-DEFAULT/15 text-neutral-900 dark:text-neutral-100' : 'border-neutral-200 dark:border-neutral-700 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800'}`}
          >
            {selectionMode ? t('segmentsList.actions.done') : t('segmentsList.actions.select')}
          </button>
        </div>
      </div>

      {editorMode && (
        <SegmentEditorModal
          mode={editorMode}
          onSuccess={created => {
            setEditorMode(null)
            setSearchParams(prev => includeSegmentKind(prev, created), { replace: true })
            queryClient.invalidateQueries({ queryKey: ['segments'] })
          }}
          onClose={() => setEditorMode(null)}
        />
      )}

      {/* Filter Bar */}
      <div className="space-y-3 mb-6">
        <div className="flex flex-wrap items-center gap-3 bg-neutral-50 dark:bg-neutral-800/40 p-3 rounded-xl border border-neutral-200 dark:border-neutral-800">
          <select
            value={sportGroup}
            onChange={e => setFilter('sport_group', e.target.value || null)}
            className="border border-neutral-200 dark:border-neutral-700 rounded-lg px-3 py-1.5 text-sm bg-white dark:bg-neutral-900 text-neutral-800 dark:text-neutral-200 focus:outline-none focus:ring-1 focus:ring-neutral-400"
          >
            <option value="">{t('segmentsList.filters.allSports')}</option>
            {visibleSportGroups.map(key => (
              <option key={key} value={key}>
                {sportGroupLabel(key)}
              </option>
            ))}
          </select>

          <div className="flex items-center gap-3 flex-wrap border-l border-neutral-200 dark:border-neutral-700 pl-3">
            {SEGMENT_TYPES.map(id => (
              <label key={id} className="flex items-center gap-1.5 cursor-pointer select-none">
                <input
                  type="checkbox"
                  checked={terrainFilter.includes(id)}
                  onChange={e => {
                    let next: string[]
                    if (e.target.checked) next = [...terrainFilter, id]
                    else next = terrainFilter.filter(t => t !== id)
                    setSegmentTypesFilter(next)
                  }}
                  className="w-3.5 h-3.5 rounded accent-accent-DEFAULT"
                />
                <span className="text-sm text-neutral-700 dark:text-neutral-300">{segmentTypeLabel(id)}</span>
              </label>
            ))}
            <label className="flex items-center gap-1.5 cursor-pointer select-none border-l border-neutral-200 dark:border-neutral-700 pl-3">
              <input
                type="checkbox"
                checked={includeCheckpointCourses}
                onChange={e => setFilter('checkpoint_courses', e.target.checked ? 'true' : zoneHidden ? 'false' : null)}
                className="w-3.5 h-3.5 rounded accent-accent-DEFAULT"
              />
              <span className="text-sm text-neutral-700 dark:text-neutral-300">
                {t('segmentsList.filters.checkpointCourses')}
              </span>
            </label>
            <label className="flex items-center gap-1.5 cursor-pointer select-none border-l border-neutral-200 dark:border-neutral-700 pl-3">
              <input
                type="checkbox"
                checked={showAllSegments}
                onChange={e => setFilter('show_all_segments', e.target.checked ? 'true' : null)}
                className="w-3.5 h-3.5 rounded accent-accent-DEFAULT"
              />
              <span className="text-sm text-neutral-500 dark:text-neutral-400">
                {t('segmentsList.filters.showAll')}
              </span>
            </label>
          </div>

          <div className="flex-1 min-w-[200px] relative">
            <input
              type="text"
              value={searchInput}
              onChange={e => handleSearchChange(e.target.value)}
              placeholder={t('segmentsList.filters.searchPlaceholder')}
              className="w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-sm pl-8 pr-3 py-1.5 text-neutral-800 dark:text-neutral-200 focus:outline-none focus:ring-1 focus:ring-neutral-400"
            />
          </div>

          <button
            onClick={() => setShowAdvanced(!showAdvanced)}
            className="flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium rounded-lg text-neutral-600 dark:text-neutral-400 hover:text-accent-DEFAULT transition-colors cursor-pointer"
          >
            {showAdvanced ? <ChevronUp className="w-4 h-4" /> : <ChevronDown className="w-4 h-4" />}
            {t('segmentsList.filters.advanced')}
            {activeFilterCount > 0 && (
              <span className="ml-1 rounded-full bg-accent-DEFAULT/20 px-2 text-[10px] text-accent-DEFAULT">
                {activeFilterCount}
              </span>
            )}
          </button>

          {(sportGroup || segmentTypesParam !== null || showAllSegments || activeFilterCount > 0 || search) && (
            <button
              onClick={() => {
                setSearchParams(new URLSearchParams(), { replace: true })
                setSearchInput('')
              }}
              className="p-1.5 rounded-lg text-neutral-400 hover:text-red-500 hover:bg-red-50 dark:hover:bg-red-900/20 transition-colors cursor-pointer"
              title={t('segmentsList.filters.reset')}
            >
              <FilterX className="w-4 h-4" />
            </button>
          )}
        </div>

        {showAdvanced && (
          <div className="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-6 p-4 bg-neutral-50/50 dark:bg-neutral-800/20 rounded-xl border border-neutral-200 dark:border-neutral-800 animate-in fade-in slide-in-from-top-2 duration-200">
            {/* Difficulty block: SAC + MTB stacked with shared combine-toggle */}
            {showDifficultyFilters && (
              <div className="space-y-3">
                <div className="space-y-2">
                  <label className="text-[11px] font-semibold tracking-wider text-neutral-500 uppercase">
                    {t('segmentEditor.sidebar.sacScale')}
                  </label>
                  <div className="flex flex-wrap gap-x-3 gap-y-1.5">
                    {SAC_SCALE_OPTIONS.map(opt => (
                      <label key={opt.value} className="flex items-center gap-1.5 cursor-pointer group">
                        <input
                          type="checkbox"
                          checked={sacFilter.includes(opt.value)}
                          onChange={e => {
                            const next = e.target.checked
                              ? [...sacFilter, opt.value]
                              : sacFilter.filter(v => v !== opt.value)
                            setFilter('sac_scale', next.length > 0 ? next : null)
                          }}
                          className="w-3.5 h-3.5 rounded accent-accent-DEFAULT"
                        />
                        <span className="text-xs text-neutral-600 dark:text-neutral-400 group-hover:text-neutral-900 dark:group-hover:text-neutral-200">
                          {opt.value}
                        </span>
                      </label>
                    ))}
                  </div>
                </div>

                <div className="space-y-2">
                  <label className="text-[11px] font-semibold tracking-wider text-neutral-500 uppercase">
                    {t('segmentEditor.sidebar.mtbScale')}
                  </label>
                  <div className="flex flex-wrap gap-x-3 gap-y-1.5">
                    {MTB_SCALE_OPTIONS.map(opt => (
                      <label key={opt.value} className="flex items-center gap-1.5 cursor-pointer group">
                        <input
                          type="checkbox"
                          checked={mtbFilter.includes(opt.value)}
                          onChange={e => {
                            const next = e.target.checked
                              ? [...mtbFilter, opt.value]
                              : mtbFilter.filter(v => v !== opt.value)
                            setFilter('mtb_scale', next.length > 0 ? next : null)
                          }}
                          className="w-3.5 h-3.5 rounded accent-accent-DEFAULT"
                        />
                        <span className="text-xs text-neutral-600 dark:text-neutral-400 group-hover:text-neutral-900 dark:group-hover:text-neutral-200">
                          {opt.value}
                        </span>
                      </label>
                    ))}
                  </div>
                </div>

                {/* Combine-toggle — visible when BOTH scales have at least one active filter */}
                {sacFilter.length > 0 && mtbFilter.length > 0 && (
                  <div className="pt-2 border-t border-neutral-200 dark:border-neutral-800/60 flex items-center gap-2 flex-wrap">
                    <span className="text-xs text-neutral-600 dark:text-neutral-400">
                      {t('segmentsList.filters.combineDifficulty')}
                    </span>
                    <div
                      className="flex gap-1"
                      role="radiogroup"
                      aria-label={t('segmentsList.filters.difficultyMatchAria')}
                      onKeyDown={e => {
                        if (e.key === 'ArrowLeft' || e.key === 'ArrowRight') {
                          e.preventDefault()
                          if (difficultyMatch === 'all') {
                            setFilter('difficulty_match', 'any')
                          } else {
                            setFilter('difficulty_match', null)
                          }
                          const btns = e.currentTarget.querySelectorAll<HTMLButtonElement>('[role="radio"]')
                          btns.forEach(btn => {
                            if (btn.getAttribute('aria-checked') === 'true') btn.focus()
                          })
                        }
                      }}
                    >
                      <Pill
                        size="sm"
                        active={difficultyMatch === 'all'}
                        onClick={() => {
                          if (difficultyMatch !== 'all') setFilter('difficulty_match', null)
                        }}
                        role="radio"
                        ariaChecked={difficultyMatch === 'all'}
                        ariaLabel={t('segmentsList.filters.matchAllAria')}
                        tabIndex={difficultyMatch === 'all' ? 0 : -1}
                      >
                        {t('segmentsList.filters.and')}
                      </Pill>
                      <Pill
                        size="sm"
                        active={difficultyMatch === 'any'}
                        onClick={() => {
                          if (difficultyMatch !== 'any') setFilter('difficulty_match', 'any')
                        }}
                        role="radio"
                        ariaChecked={difficultyMatch === 'any'}
                        ariaLabel={t('segmentsList.filters.matchAnyAria')}
                        tabIndex={difficultyMatch === 'any' ? 0 : -1}
                      >
                        {t('segmentsList.filters.or')}
                      </Pill>
                    </div>
                  </div>
                )}
              </div>
            )}

            {/* Surface — #3 fix: multi-select checkboxes analog SAC/MTB (was single-select dropdown) */}
            {showSurfaceFilters && (
              <div className="space-y-2">
                <label className="text-[11px] font-semibold tracking-wider text-neutral-500 uppercase">
                  {t('segmentsList.filters.surface')}
                </label>
                <div className="flex flex-wrap gap-x-3 gap-y-1.5">
                  {SURFACE_DROPDOWN_OPTIONS.filter(o => o !== 'Wechselnd').map(opt => (
                    <label key={opt} className="flex items-center gap-1.5 cursor-pointer group">
                      <input
                        type="checkbox"
                        checked={surfaceFilter.includes(opt)}
                        onChange={e => {
                          const next = e.target.checked ? [...surfaceFilter, opt] : surfaceFilter.filter(v => v !== opt)
                          setFilter('surface', next.length > 0 ? next : null)
                        }}
                        className="w-3.5 h-3.5 rounded accent-accent-DEFAULT"
                      />
                      <span className="text-xs text-neutral-600 dark:text-neutral-400 group-hover:text-neutral-900 dark:group-hover:text-neutral-200">
                        {surfaceLabel(opt)}
                      </span>
                    </label>
                  ))}
                </div>
              </div>
            )}

            <div className="space-y-2">
              <label className="text-[11px] font-semibold tracking-wider text-neutral-500 uppercase">
                {t('segmentsList.filters.elevationProfile')}
              </label>
              <div className="flex flex-wrap gap-x-3 gap-y-1.5">
                {ELEVATION_KIND_ALL.map(kind => (
                  <label key={kind} className="flex items-center gap-1.5 cursor-pointer group">
                    <input
                      type="checkbox"
                      checked={elevationKind === kind}
                      onChange={e => setFilter('elevation_kind', e.target.checked ? kind : null)}
                      className="w-3.5 h-3.5 rounded accent-accent-DEFAULT"
                    />
                    <span className="text-xs text-neutral-600 dark:text-neutral-400 group-hover:text-neutral-900 dark:group-hover:text-neutral-200">
                      {t(`segmentsList.elevationKinds.${kind}`)}
                    </span>
                  </label>
                ))}
              </div>
            </div>

            {/* Visibility — multi-checkbox: both checked = default (all), one checked = filter */}
            <div className="space-y-2">
              <label className="text-[11px] font-semibold tracking-wider text-neutral-500 uppercase">
                {t('segmentsList.filters.visibility')}
              </label>
              <div className="flex flex-wrap gap-x-3 gap-y-1.5">
                {VISIBILITY_ALL.map(v => {
                  const label = t(`segmentsList.visibility.${v}`)
                  // B2: Set-based handler — single source of truth.
                  // Empty filter == both active (default). We expand to full set for toggle logic.
                  const current = new Set<string>(visibilityFilter.length === 0 ? VISIBILITY_ALL : visibilityFilter)
                  const isChecked = current.has(v)
                  return (
                    <label key={v} className="flex items-center gap-1.5 cursor-pointer group">
                      <input
                        type="checkbox"
                        checked={isChecked}
                        onChange={() => {
                          const next = new Set(current)
                          if (next.has(v)) next.delete(v)
                          else next.add(v)
                          // Prevent unchecking the last active option — must keep at least one (#10)
                          if (next.size === 0) return
                          // Both selected == default state → clear filter param (B1: canonical URL #8)
                          if (next.size === VISIBILITY_ALL.length) setFilter('visibility', null)
                          // Deterministic order: public before private/shared
                          else
                            setFilter(
                              'visibility',
                              VISIBILITY_ALL.filter(k => next.has(k)),
                            )
                        }}
                        className="w-3.5 h-3.5 rounded accent-accent-DEFAULT"
                      />
                      <span className="text-xs text-neutral-600 dark:text-neutral-400 group-hover:text-neutral-900 dark:group-hover:text-neutral-200">
                        {label}
                      </span>
                    </label>
                  )
                })}
              </div>
              <label className="flex items-center gap-1.5 pt-1.5 cursor-pointer group">
                <input
                  type="checkbox"
                  checked={zoneHidden}
                  onChange={e => setZoneHiddenFilter(e.target.checked)}
                  className="w-3.5 h-3.5 rounded accent-accent-DEFAULT"
                />
                <span className="text-xs text-neutral-600 dark:text-neutral-400 group-hover:text-neutral-900 dark:group-hover:text-neutral-200">
                  {t('segmentsList.filters.zoneHidden')}
                </span>
              </label>
            </div>
          </div>
        )}
      </div>

      {/* Bulk Action Toolbar */}
      {selectedIds.size > 0 && (
        <div className="flex flex-wrap items-center gap-3 p-3 bg-neutral-100 dark:bg-neutral-800 rounded-lg mb-4">
          <span className="text-sm font-medium text-neutral-900 dark:text-neutral-100">
            {t('segmentsList.selection.selected', { count: selectedIds.size })}
          </span>
          <button
            onClick={() => setSelectedIds(new Set(segments.map((s: Segment) => s.id)))}
            className="px-2.5 py-1 text-xs font-medium rounded-lg border border-neutral-300 dark:border-neutral-600 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-200 dark:hover:bg-neutral-700 cursor-pointer transition-colors"
          >
            {t('segmentsList.actions.selectAll')}
          </button>
          <button
            onClick={() => setSelectedIds(new Set())}
            className="px-2.5 py-1 text-xs font-medium rounded-lg border border-neutral-300 dark:border-neutral-600 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-200 dark:hover:bg-neutral-700 cursor-pointer transition-colors"
          >
            {t('segmentsList.actions.clearSelection')}
          </button>
          <button
            onClick={() => handleBulkExport('gpx')}
            className="px-2.5 py-1 text-xs font-medium rounded-lg border border-neutral-300 dark:border-neutral-600 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-200 dark:hover:bg-neutral-700 cursor-pointer transition-colors"
          >
            {t('segmentsList.actions.exportFormat', { format: 'GPX' })}
          </button>
          <button
            onClick={() => handleBulkExport('geojson')}
            className="px-2.5 py-1 text-xs font-medium rounded-lg border border-neutral-300 dark:border-neutral-600 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-200 dark:hover:bg-neutral-700 cursor-pointer transition-colors"
          >
            {t('segmentsList.actions.exportFormat', { format: 'GeoJSON' })}
          </button>
          <button
            onClick={() => setConfirmBulkDelete(true)}
            className="px-2.5 py-1 text-xs font-medium rounded-lg bg-red-600 text-white hover:bg-red-700 cursor-pointer transition-colors"
          >
            {t('common.delete')}
          </button>
        </div>
      )}

      {/* Bulk Delete Confirmation Dialog */}
      {confirmBulkDelete && (
        <div
          className="fixed inset-0 z-50 flex items-center justify-center bg-black/50"
          onClick={() => setConfirmBulkDelete(false)}
          role="dialog"
          aria-modal="true"
          aria-labelledby="bulk-delete-title"
        >
          <div
            className="bg-white dark:bg-neutral-900 p-6 rounded-xl shadow-2xl max-w-sm w-full mx-4"
            onClick={e => e.stopPropagation()}
          >
            <h3 id="bulk-delete-title" className="text-base font-semibold text-neutral-900 dark:text-neutral-100 mb-2">
              {t('segmentsList.bulkDelete.title')}
            </h3>
            <p className="text-sm text-neutral-600 dark:text-neutral-400 mb-5">
              {t('segmentsList.bulkDelete.message', { count: selectedIds.size })}{' '}
              {t('segmentsList.bulkDelete.osmSkipped')}
            </p>
            <div className="flex gap-2 justify-end">
              <button
                onClick={() => setConfirmBulkDelete(false)}
                className="px-3 py-1.5 text-sm font-medium rounded-lg border border-neutral-200 dark:border-neutral-700 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800 cursor-pointer transition-colors"
              >
                {t('common.cancel')}
              </button>
              <button
                onClick={() => bulkDeleteMut.mutate()}
                disabled={bulkDeleteMut.isPending}
                className="px-3 py-1.5 text-sm font-medium rounded-lg bg-red-600 text-white hover:bg-red-700 disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer transition-colors"
              >
                {bulkDeleteMut.isPending ? t('segmentsList.bulkDelete.deleting') : t('segmentsList.bulkDelete.confirm')}
              </button>
            </div>
          </div>
        </div>
      )}

      {/* Segment Cards */}
      {segments.length === 0 ? (
        <div className="flex flex-col items-center justify-center h-48 gap-3 text-neutral-400">
          <p className="text-sm">
            {t(`segmentsList.empty.${zoneHidden ? 'zoneHidden' : riddenOrOwnEmpty ? 'riddenOrOwn' : 'default'}`)}
          </p>
          {riddenOrOwnEmpty && (
            <button
              onClick={() => setFilter('show_all_segments', 'true')}
              className="px-3 py-1.5 text-xs rounded-lg border border-neutral-200 dark:border-neutral-700 text-neutral-600 dark:text-neutral-400 hover:bg-neutral-50 dark:hover:bg-neutral-800 cursor-pointer transition-colors"
            >
              {t('segmentsList.filters.showAll')}
            </button>
          )}
        </div>
      ) : (
        <div className="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-4">
          {segments.map(segment => (
            <div
              key={segment.id}
              onClick={() => (selectionMode ? toggleSelect(segment.id) : navigate(`/segments/${segment.id}`))}
              className={`relative rounded-xl border p-4 transition-all cursor-pointer group ${
                selectionMode && selectedIds.has(segment.id)
                  ? 'border-accent-DEFAULT bg-accent-DEFAULT/10 dark:bg-accent-DEFAULT/15 shadow-sm'
                  : 'border-neutral-200 dark:border-neutral-800 hover:border-neutral-300 dark:hover:border-neutral-700 hover:shadow-sm'
              } ${
                segment.visibility === 'private' && segment.created_by !== me?.user_id ? 'ring-1 ring-neutral-600' : ''
              }`}
            >
              {selectionMode && (
                <input
                  type="checkbox"
                  checked={selectedIds.has(segment.id)}
                  onChange={() => toggleSelect(segment.id)}
                  onClick={e => e.stopPropagation()}
                  className="absolute top-3 left-3 h-4 w-4 accent-accent-DEFAULT z-10 cursor-pointer"
                />
              )}
              <div className={`flex items-start justify-between mb-2 ${selectionMode ? 'pl-6' : ''}`}>
                <div className="flex items-center gap-2 min-w-0">
                  <svg
                    className={`w-5 h-5 flex-shrink-0 ${SPORT_GROUP_COLORS[segment.sport_group] ?? 'text-neutral-500'}`}
                    viewBox="0 0 24 24"
                    fill={segmentGroupColor(segment.sport_group, getSportColor, 'currentColor')}
                  >
                    <path d={SPORT_GROUP_ICONS[segment.sport_group] ?? SPORT_GROUP_ICONS.generic} />
                  </svg>
                  <h3 className="font-medium text-neutral-900 dark:text-neutral-100 group-hover:text-accent-DEFAULT transition-colors truncate">
                    {segment.name}
                  </h3>
                  <VisibilityIcon segment={segment} />
                  {segment.course_kind !== 'checkpoint_sequence' &&
                    ['trail', 'wintersport'].includes(segment.segment_type) && (
                      <DifficultyBadge
                        sac={segment.segment_type_meta?.sac_scale as string}
                        mtb={segment.segment_type_meta?.mtb_scale as string}
                        color={segment.segment_type_meta?.difficulty_color as string}
                      />
                    )}
                </div>
                <div
                  className={`flex items-center gap-1 flex-shrink-0 pointer-coarse:-my-2 pointer-coarse:-mr-2 pointer-coarse:gap-0 pointer-coarse:[&>button]:p-3 ${selectionMode ? 'hidden' : isSegmentRecomputing(segment.id) ? 'opacity-100' : 'opacity-0 group-hover:opacity-100 focus-within:opacity-100 pointer-coarse:opacity-100'}`}
                >
                  <button
                    onClick={e => {
                      e.stopPropagation()
                      setSelectedSegmentId(segment.id)
                    }}
                    className="p-1 rounded text-neutral-400 hover:text-amber-500 hover:bg-amber-50 dark:hover:bg-amber-900/20 cursor-pointer transition-colors"
                    title={t('segmentsList.leaderboard.title')}
                  >
                    <svg className="w-4 h-4" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2}>
                      <path
                        strokeLinecap="round"
                        strokeLinejoin="round"
                        d="M9 12l2 2 4-4M7.835 4.697a3.42 3.42 0 001.946-.806 3.42 3.42 0 014.438 0 3.42 3.42 0 001.946.806 3.42 3.42 0 013.138 3.138 3.42 3.42 0 00.806 1.946 3.42 3.42 0 010 4.438 3.42 3.42 0 00-.806 1.946 3.42 3.42 0 01-3.138 3.138 3.42 3.42 0 00-1.946.806 3.42 3.42 0 01-4.438 0 3.42 3.42 0 00-1.946-.806 3.42 3.42 0 01-3.138-3.138 3.42 3.42 0 00-.806-1.946 3.42 3.42 0 010-4.438 3.42 3.42 0 00.806-1.946 3.42 3.42 0 013.138-3.138z"
                      />
                    </svg>
                  </button>
                  {!isImportedLift(segment) && (segment.created_by === me?.user_id || me?.is_admin) && (
                    <button
                      aria-label={t('segmentDetail.actions.edit')}
                      onClick={e => {
                        e.stopPropagation()
                        setEditingSegment(segment)
                      }}
                      className="p-1 rounded text-neutral-400 hover:text-accent-DEFAULT hover:bg-accent-100 dark:hover:bg-accent-100/20 cursor-pointer"
                    >
                      <svg className="w-4 h-4" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2}>
                        <path
                          strokeLinecap="round"
                          strokeLinejoin="round"
                          d="M11 5H6a2 2 0 00-2 2v11a2 2 0 002 2h11a2 2 0 002-2v-5m-1.414-9.414a2 2 0 112.828 2.828L11.828 15H9v-2.828l8.586-8.586z"
                        />
                      </svg>
                    </button>
                  )}
                  {segmentRecomputeAvailable && !isImportedLift(segment) && (
                    <button
                      title={t('segmentDetail.actions.recomputeTitle')}
                      onClick={e => handleRecompute(e, segment.id)}
                      disabled={isSegmentRecomputing(segment.id)}
                      className={`p-1 rounded cursor-pointer ${isSegmentRecomputing(segment.id) ? 'text-accent-DEFAULT' : 'text-neutral-400 hover:text-blue-500'}`}
                    >
                      <svg
                        className={`w-4 h-4 ${isSegmentRecomputing(segment.id) ? 'animate-spin' : ''}`}
                        fill="none"
                        viewBox="0 0 24 24"
                        stroke="currentColor"
                        strokeWidth={2}
                      >
                        <path
                          strokeLinecap="round"
                          strokeLinejoin="round"
                          d="M4 4v5h.582m15.356 2A8.001 8.001 0 004.582 9m0 0H9m11 11v-5h-.581m0 0a8.003 8.003 0 01-15.357-2m15.357 2H15"
                        />
                      </svg>
                    </button>
                  )}
                  {!isImportedLift(segment) && (segment.created_by === me?.user_id || me?.is_admin) && (
                    <button
                      aria-label={t('segmentDetail.actions.delete')}
                      onClick={e => handleDelete(e, segment.id)}
                      className="p-1 rounded text-neutral-400 hover:text-red-500 cursor-pointer"
                    >
                      <Trash2 className="w-4 h-4" />
                    </button>
                  )}
                </div>
              </div>
              <div className="flex flex-wrap gap-x-4 gap-y-1 text-xs text-neutral-600 dark:text-neutral-300">
                {segment.distance_m != null && <span>{formatDistance(segment.distance_m)}</span>}
                {segment.elevation_gain_m != null && segment.elevation_gain_m > 0 && (
                  <span>+{formatElevation(segment.elevation_gain_m)}</span>
                )}
                <span>
                  {t('segmentDetail.stats.efforts', { count: segment.effort_count })}
                  {segment.ridden_count > 0 && (
                    <span className="ml-1">
                      · {t('segmentsList.cards.ownEfforts', { count: segment.ridden_count })}
                    </span>
                  )}
                </span>
                {!!segment.segment_type_meta?.surface && (
                  <span className="italic">{surfaceLabel(String(segment.segment_type_meta.surface))}</span>
                )}
                {segment.course_kind === 'checkpoint_sequence' && segment.control_summary && (
                  <span>
                    {t('segmentDetail.controls.checkpoints', { count: segment.control_summary.control_count })}
                  </span>
                )}
              </div>

              <div className="flex items-center gap-2 mt-2">
                <span className="inline-block px-2 py-0.5 text-xs rounded-full bg-neutral-100 dark:bg-neutral-800 text-neutral-600 dark:text-neutral-400">
                  {sportGroupLabel(segment.sport_group)}
                </span>
                {segment.course_kind === 'checkpoint_sequence' ? (
                  <span className="inline-block px-2 py-0.5 text-xs rounded-full bg-neutral-100 dark:bg-neutral-800 text-neutral-600 dark:text-neutral-400">
                    {t('segmentDetail.metadata.checkpointCourse')}
                  </span>
                ) : (
                  segment.segment_type !== 'standard' && (
                    <span className="inline-block px-2 py-0.5 text-xs rounded-full bg-neutral-100 dark:bg-neutral-800 text-neutral-600 dark:text-neutral-400">
                      {segmentTypeLabel(segment.segment_type)}
                    </span>
                  )
                )}
              </div>
            </div>
          ))}
        </div>
      )}

      {hasNextPage && (
        <div ref={sentinelRef} className="h-8 flex items-center justify-center mt-4">
          {isFetchingNextPage && <span className="text-sm text-neutral-400">{t('common.loading')}</span>}
        </div>
      )}

      {/* Leaderboard Modal */}
      {selectedSegmentId && (
        <LeaderboardModal
          segmentId={selectedSegmentId}
          segmentName={segments.find(s => s.id === selectedSegmentId)?.name ?? t('segmentDetail.fallbackName')}
          segment={segments.find(s => s.id === selectedSegmentId)}
          onClose={() => setSelectedSegmentId(null)}
          dateLocale={dateLocale}
        />
      )}

      {editingSegment && <SegmentEditModal segment={editingSegment} onClose={() => setEditingSegment(null)} />}
    </div>
  )
}

function LeaderboardModal({
  segmentId,
  segmentName,
  segment,
  onClose,
  dateLocale,
}: {
  segmentId: string
  segmentName: string
  segment?: Segment
  onClose: () => void
  dateLocale: string
}) {
  const { t } = useTranslation()
  const [direction, setDirection] = useState<'all' | 'forward' | 'reverse'>('all')
  const [audience, setAudience] = useState<'all' | 'mine'>('all')
  const [leaderboardScope, setLeaderboardScope] =
    useState<NonNullable<SegmentLeaderboardQuery['scope']>>('current_version')

  const isCheckpointCourse = segment?.course_kind === 'checkpoint_sequence'
  useEffect(() => {
    if (isCheckpointCourse && direction === 'reverse') setDirection('all')
  }, [direction, isCheckpointCourse])

  const effectiveDirection = isCheckpointCourse && direction === 'reverse' ? 'all' : direction
  const isReverse = effectiveDirection === 'all' ? undefined : effectiveDirection === 'forward' ? false : true
  const leaderboardQuery = useMemo<SegmentLeaderboardQuery>(
    () => ({
      is_reverse: isReverse,
      only_mine: audience === 'mine',
      scope: leaderboardScope,
      ...(leaderboardScope === 'current_version' || leaderboardScope === 'version'
        ? { version_id: segment?.segment_version_id }
        : {}),
      ...(leaderboardScope === 'equivalence_group'
        ? { leaderboard_equivalence_group_id: segment?.leaderboard_equivalence_group_id }
        : {}),
    }),
    [audience, isReverse, leaderboardScope, segment?.leaderboard_equivalence_group_id, segment?.segment_version_id],
  )

  const { data: entries = [], isLoading } = useQuery({
    queryKey: ['segment-leaderboard', segmentId, leaderboardQuery],
    queryFn: () => fetchSegmentLeaderboard(segmentId, leaderboardQuery),
  })

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/50" onClick={onClose}>
      <div
        className="bg-white dark:bg-neutral-900 rounded-xl shadow-2xl max-w-2xl w-full mx-4 max-h-[80vh] flex flex-col"
        onClick={e => e.stopPropagation()}
      >
        <div className="flex items-center justify-between p-4 border-b border-neutral-200 dark:border-neutral-800">
          <div>
            <h2 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
              {t('segmentsList.leaderboard.title')}
            </h2>
            <p className="text-sm text-neutral-500 dark:text-neutral-400">{segmentName}</p>
          </div>
          <div className="flex items-center gap-3">
            {/* Scope: all / mine */}
            <div className="flex gap-1">
              {(['all', 'mine'] as const).map(s => (
                <button
                  key={s}
                  onClick={() => setAudience(s)}
                  className={`px-2 py-1 text-xs rounded cursor-pointer ${audience === s ? 'bg-neutral-700 text-white dark:bg-neutral-200 dark:text-neutral-900' : 'bg-neutral-100 dark:bg-neutral-800 text-neutral-500 dark:text-neutral-400 hover:bg-neutral-200 dark:hover:bg-neutral-700'}`}
                >
                  {s === 'all' ? t('common.all') : t('segmentsList.leaderboard.onlyMine')}
                </button>
              ))}
            </div>
            <select
              aria-label={t('segmentsList.leaderboard.scopeAria')}
              value={leaderboardScope}
              onChange={event =>
                setLeaderboardScope(event.target.value as NonNullable<SegmentLeaderboardQuery['scope']>)
              }
              className="rounded bg-neutral-100 px-2 py-1 text-xs text-neutral-700 dark:bg-neutral-800 dark:text-neutral-200"
            >
              <option value="current_version">{t('segmentsList.leaderboard.scopes.currentVersion')}</option>
              <option value="equivalence_group" disabled={!segment?.leaderboard_equivalence_group_id}>
                {t('segmentsList.leaderboard.scopes.equivalenceGroup')}
              </option>
              <option value="sport_overall">{t('segmentsList.leaderboard.scopes.overall')}</option>
            </select>
            {/* Direction */}
            <div className="flex gap-1">
              {(isCheckpointCourse ? (['all', 'forward'] as const) : (['all', 'forward', 'reverse'] as const)).map(
                dir => (
                  <button
                    key={dir}
                    onClick={() => setDirection(dir)}
                    className={`px-2 py-1 text-xs rounded cursor-pointer ${effectiveDirection === dir ? 'bg-accent-DEFAULT text-white' : 'bg-neutral-100 dark:bg-neutral-800 text-neutral-500 dark:text-neutral-400 hover:bg-neutral-200 dark:hover:bg-neutral-700'}`}
                  >
                    {dir === 'all' ? t('common.all') : dir === 'forward' ? '→' : '←'}
                  </button>
                ),
              )}
            </div>
            <button
              onClick={onClose}
              className="cursor-pointer p-2 rounded-lg text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors"
            >
              <svg className="w-5 h-5" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2}>
                <path strokeLinecap="round" strokeLinejoin="round" d="M6 18L18 6M6 6l12 12" />
              </svg>
            </button>
          </div>
        </div>

        <div className="overflow-y-auto flex-1 p-4">
          {isLoading ? (
            <div className="flex items-center justify-center h-32 text-neutral-400">
              {t('segmentsList.leaderboard.loading')}
            </div>
          ) : entries.length === 0 ? (
            <div className="flex items-center justify-center h-32 text-neutral-400">
              {t('segmentsList.leaderboard.empty')}
            </div>
          ) : (
            <table className="w-full text-sm">
              <thead>
                <tr className="border-b border-neutral-200 dark:border-neutral-700">
                  <th className="text-left px-3 py-2 text-xs font-medium text-neutral-500 dark:text-neutral-400">
                    {t('segmentsList.leaderboard.columns.rank')}
                  </th>
                  <th className="text-left px-3 py-2 text-xs font-medium text-neutral-500 dark:text-neutral-400">
                    {t('segmentsList.leaderboard.columns.athlete')}
                  </th>
                  <th className="text-right px-3 py-2 text-xs font-medium text-neutral-500 dark:text-neutral-400">
                    {t('segmentsList.leaderboard.columns.time')}
                  </th>
                  <th className="text-left px-3 py-2 text-xs font-medium text-neutral-500 dark:text-neutral-400">
                    {t('segmentsList.leaderboard.columns.date')}
                  </th>
                  <th className="text-left px-3 py-2 text-xs font-medium text-neutral-500 dark:text-neutral-400">
                    {t('segmentsList.leaderboard.columns.gear')}
                  </th>
                </tr>
              </thead>
              <tbody>
                {entries.map((entry, i) => (
                  <tr
                    key={`${entry.activity_id}-${i}`}
                    className={`border-b border-neutral-100 dark:border-neutral-800 ${i % 2 !== 0 ? 'bg-neutral-50/50 dark:bg-neutral-800/20' : ''}`}
                  >
                    <td className="px-3 py-2 text-neutral-900 dark:text-neutral-100">
                      {entry.rank_overall != null ? (
                        entry.rank_overall === 1 ? (
                          <span className="inline-flex items-center justify-center w-6 h-6 rounded-full bg-amber-100 dark:bg-amber-900/30 text-amber-700 dark:text-amber-400 font-bold text-xs">
                            1
                          </span>
                        ) : (
                          <span className="text-neutral-600 dark:text-neutral-400">#{entry.rank_overall}</span>
                        )
                      ) : (
                        <span className="text-neutral-600 dark:text-neutral-400">–</span>
                      )}
                    </td>
                    <td className="px-3 py-2 text-neutral-900 dark:text-neutral-100">{entry.display_name}</td>
                    <td className="px-3 py-2 text-right tabular-nums text-neutral-900 dark:text-neutral-100">
                      {fmtDuration(entry.elapsed_time_s)}
                    </td>
                    <td className="px-3 py-2 text-neutral-500 dark:text-neutral-400">
                      {fmtDateNumeric(entry.started_at, undefined, dateLocale)}
                    </td>
                    <td className="px-3 py-2 text-neutral-500 dark:text-neutral-400">{entry.gear_name ?? '--'}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </div>
      </div>
    </div>
  )
}
