import { useCallback, useId, useMemo, useState, type ReactNode } from 'react'
import { Link, useSearchParams } from 'react-router-dom'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { Trophy, RotateCcw } from 'lucide-react'
import { Spinner } from '@/components/ui/Spinner'
import { Tabs, TabsList, TabsTrigger, TabsContent } from '@/components/ui/tabs'
import {
  ALL_RECORDS,
  fetchPersonalRecords,
  fetchExclusions,
  removeExclusion,
  recalcBestEfforts,
  type BestEffortExclusion,
} from '@/api/bestEfforts'
import { fetchSegmentPRs } from '@/api/segments'
import { categoryLabel as getCategoryLabel } from '@/lib/bestEffortLabels'
import { useToast } from '@/lib/toast'
import { cn } from '@/lib/utils'
import {
  MAIN_CATEGORIES,
  MAIN_CATEGORY_ORDER,
  MAIN_CATEGORY_COLORS,
  SUB_FILTERS,
  POWER_CURVE_GROUPS,
  CATEGORY_PREFIXES,
  getMainCategoryLabel,
  getSubFilters,
  matchesSportGroup,
  recordGroupColor,
  type MainCategory,
} from '@/lib/recordsConstants'
import { useSportColor } from '@/lib/globalSportSettings'
import { yearOf } from '@/lib/accountDay'
import { fmtDateTimeMedium } from '@/lib/format'
import { invalidateAfterRecordExclusion } from '@/lib/countingInvalidation'
import { useAccountToday } from '@/providers/UserProvider'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { HighlightBanner } from '@/components/records/HighlightBanner'
import { SportCard } from '@/components/records/SportCard'
import { CategoryGrid } from '@/components/records/CategoryGrid'
import { DetailTable } from '@/components/records/DetailTable'
import { SuperlativeBar } from '@/components/records/SuperlativeBar'
import { SubFilterPills } from '@/components/records/SubFilterPills'
import { PowerDurationChart } from '@/components/records/PowerDurationChart'
import { SegmentSection } from '@/components/records/SegmentSection'
import { PRProgressionChart } from '@/components/records/PRProgressionChart'

// ── Excluded List ──────────────────────────────────────────────────────────

function useExclusionLabel() {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  return (category: string) =>
    category === ALL_RECORDS ? t('counting.areas.records.label') : getCategoryLabel(category, language)
}

interface ExcludedListProps {
  excluded: BestEffortExclusion[]
  onReinclude: (activityId: string, category: string) => void
  reincludingKey: string | null
}

function ExcludedList({ excluded, onReinclude, reincludingKey }: ExcludedListProps) {
  const { t } = useTranslation()
  const exclusionLabel = useExclusionLabel()
  const listId = useId()
  if (excluded.length === 0) {
    return (
      <div className="flex flex-col items-center justify-center py-10 gap-2 text-neutral-400 dark:text-neutral-500">
        <p className="text-sm">{t('records.excluded.empty')}</p>
      </div>
    )
  }

  return (
    <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 bg-white dark:bg-neutral-900 overflow-hidden divide-y divide-neutral-50 dark:divide-neutral-800/50">
      {excluded.map(entry => {
        const key = `${entry.activity_id}-${entry.category}`
        const rowId = `${listId}-${key}`
        const isProcessing = reincludingKey === key
        return (
          <div key={key} className="flex flex-wrap items-center gap-3 px-4 py-3">
            <div className="min-w-0 flex-1 basis-44">
              <Link
                id={`${rowId}-activity`}
                to={`/activities/${entry.activity_id}`}
                className="text-sm text-neutral-700 dark:text-neutral-300 hover:text-accent-DEFAULT transition-colors"
              >
                <time dateTime={entry.started_at}>{fmtDateTimeMedium(entry.started_at)}</time>{' '}
                <span className="ml-2 text-xs text-neutral-500 dark:text-neutral-400">
                  {t('records.excluded.activityShort', { id: entry.activity_id.slice(0, 8) })}
                </span>
              </Link>
              <div id={`${rowId}-category`} className="text-xs text-neutral-600 dark:text-neutral-400">
                {exclusionLabel(entry.category)}
              </div>
            </div>
            <button
              id={`${rowId}-action`}
              aria-labelledby={`${rowId}-action ${rowId}-activity ${rowId}-category`}
              onClick={() => onReinclude(entry.activity_id, entry.category)}
              disabled={isProcessing}
              className={cn(
                'text-xs px-3 py-1 rounded-md font-medium transition-colors',
                'bg-neutral-100 hover:bg-neutral-200 dark:bg-neutral-800 dark:hover:bg-neutral-700',
                'text-neutral-700 dark:text-neutral-300',
                isProcessing && 'opacity-50 cursor-not-allowed',
              )}
            >
              {isProcessing ? t('records.excluded.reincluding') : t('records.excluded.reinclude')}
            </button>
          </div>
        )
      })}
    </div>
  )
}

// Overview and sport tabs share the same list and in-flight re-inclusion.
function useRecordExclusions() {
  const exclusionLabel = useExclusionLabel()
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const { addToast } = useToast()
  const {
    data: excluded = [],
    isLoading: loadingExclusions,
    isError: exclusionsError,
  } = useQuery({
    queryKey: ['best-effort-exclusions'],
    queryFn: fetchExclusions,
    staleTime: 60 * 1000,
  })

  const reincludeMutation = useMutation({
    mutationFn: ({ activityId, category }: { activityId: string; category: string }) =>
      removeExclusion(activityId, category),
    onSuccess: (_, { activityId, category }) => {
      invalidateAfterRecordExclusion(queryClient, activityId, category)
      addToast({ type: 'success', title: t('records.toasts.reincluded', { category: exclusionLabel(category) }) })
    },
    onError: () => {
      addToast({
        type: 'error',
        duration: 0,
        title: t('records.toasts.reincludeErrorTitle'),
        message: t('records.toasts.reincludeErrorMessage'),
      })
    },
  })

  const exclusionsLabel = (
    <>
      {t('records.tabs.excluded')}
      {excluded.length > 0 && <span className="ml-1.5 text-xs opacity-60">({excluded.length})</span>}
    </>
  )
  const exclusionsPanel = (
    <div className="space-y-3">
      <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('records.excluded.description')}</p>
      {loadingExclusions || exclusionsError ? (
        <p className="text-sm">{t(exclusionsError ? 'records.loadError' : 'records.loading')}</p>
      ) : (
        <ExcludedList
          excluded={excluded}
          onReinclude={(activityId, category) => reincludeMutation.mutate({ activityId, category })}
          reincludingKey={
            reincludeMutation.isPending
              ? `${reincludeMutation.variables.activityId}-${reincludeMutation.variables.category}`
              : null
          }
        />
      )}
    </div>
  )

  return { exclusionsLabel, exclusionsPanel }
}

interface RecordStatusProps {
  isLoading: boolean
  isError: boolean
  isEmpty: boolean
}

function RecordStatus({ isLoading, isError, isEmpty }: RecordStatusProps) {
  const { t } = useTranslation()
  if (isLoading) {
    return (
      <div className="flex items-center justify-center py-16 text-sm text-neutral-400">
        <Spinner className="h-6 w-6 mr-3 text-accent-DEFAULT" />
        {t('records.loading')}
      </div>
    )
  }
  if (isError) {
    return (
      <div className="flex items-center justify-center py-12 text-sm text-rose-500 dark:text-rose-400">
        {t('records.loadError')}
      </div>
    )
  }
  if (!isEmpty) return null
  return (
    <div className="flex flex-col items-center justify-center py-16 gap-3 text-neutral-400 dark:text-neutral-500">
      <Trophy className="w-10 h-10 opacity-30" />
      <p className="text-sm">{t('records.empty')}</p>
    </div>
  )
}

function useRecordFilters() {
  const [searchParams, setSearchParams] = useSearchParams()
  const mainCategory = (searchParams.get('sport') as MainCategory) ?? null
  const rawSubFilter = searchParams.get('sub') ?? null
  const year = searchParams.get('year') ?? ''
  const categoryTab = searchParams.get('tab') ?? 'distanz'

  const subFilter = useMemo(() => {
    if (!mainCategory || !rawSubFilter) return null
    const filters = SUB_FILTERS[mainCategory]
    const byKey = filters.find(filter => filter.key === rawSubFilter)
    if (byKey) return byKey.key
    return filters.find(filter => filter.label === rawSubFilter)?.key ?? null
  }, [mainCategory, rawSubFilter])

  const setMainCategory = (cat: MainCategory | null) => {
    setSearchParams(
      prev => {
        if (cat) prev.set('sport', cat)
        else prev.delete('sport')
        prev.delete('sub')
        prev.delete('tab')
        return prev
      },
      { replace: true },
    )
  }

  const setSubFilter = (key: string | null) => {
    setSearchParams(
      prev => {
        if (key) prev.set('sub', key)
        else prev.delete('sub')
        return prev
      },
      { replace: true },
    )
  }

  const setYear = (y: string) => {
    setSearchParams(
      prev => {
        if (y) prev.set('year', y)
        else prev.delete('year')
        return prev
      },
      { replace: true },
    )
  }

  const setCategoryTab = (tab: string) => {
    setSearchParams(
      prev => {
        prev.set('tab', tab)
        return prev
      },
      { replace: true },
    )
  }

  return { mainCategory, subFilter, year, categoryTab, setMainCategory, setSubFilter, setYear, setCategoryTab }
}

function useCategoryColor() {
  const getSportColor = useSportColor()
  return useCallback(
    (category: MainCategory, groups = MAIN_CATEGORIES[category], fallback = MAIN_CATEGORY_COLORS[category]) =>
      recordGroupColor(groups, getSportColor, fallback),
    [getSportColor],
  )
}

interface RecordNavigationProps {
  filters: ReturnType<typeof useRecordFilters>
  categories: MainCategory[]
  hasSportTabs: boolean
  showingExclusions: boolean
  exclusionsLabel: ReactNode
}

function RecordNavigation({
  filters,
  categories,
  hasSportTabs,
  showingExclusions,
  exclusionsLabel,
}: RecordNavigationProps) {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const thisYear = yearOf(useAccountToday())
  const categoryColor = useCategoryColor()
  const { mainCategory, setMainCategory, year, setYear, setCategoryTab } = filters
  return (
    <div className="flex items-center gap-2 mb-5 flex-wrap">
      {/* All sports */}
      <button
        onClick={() => setMainCategory(null)}
        className={cn(
          'flex items-center gap-1.5 px-3 py-1.5 rounded-full text-sm font-medium transition-colors border',
          mainCategory === null && !showingExclusions
            ? 'bg-accent-DEFAULT text-white border-accent-DEFAULT'
            : 'bg-transparent text-neutral-600 dark:text-neutral-400 border-neutral-300 dark:border-neutral-700 hover:border-neutral-400 dark:hover:border-neutral-500 hover:text-neutral-800 dark:hover:text-neutral-200',
        )}
      >
        {t('common.all')}
      </button>

      {/* Per-sport tabs */}
      {categories.map(cat => (
        <button
          key={cat}
          onClick={() => setMainCategory(cat)}
          className={cn(
            'flex items-center gap-1.5 px-3 py-1.5 rounded-full text-sm font-medium transition-colors border',
            mainCategory === cat
              ? 'bg-accent-DEFAULT text-white border-accent-DEFAULT'
              : 'bg-transparent text-neutral-600 dark:text-neutral-400 border-neutral-300 dark:border-neutral-700 hover:border-neutral-400 dark:hover:border-neutral-500 hover:text-neutral-800 dark:hover:text-neutral-200',
          )}
        >
          <span
            className={cn('w-2 h-2 rounded-full shrink-0', mainCategory === cat && 'ring-1 ring-inset ring-current')}
            style={{
              backgroundColor: categoryColor(cat, MAIN_CATEGORIES[cat], mainCategory === cat ? 'white' : undefined),
            }}
          />
          {getMainCategoryLabel(cat, language)}
        </button>
      ))}

      {!hasSportTabs && (
        <button
          type="button"
          onClick={() => setCategoryTab('ausgeschlossen')}
          aria-pressed={showingExclusions}
          className={cn(
            'rounded-full border px-3 py-1.5 text-sm font-medium',
            showingExclusions
              ? 'border-accent-DEFAULT bg-accent-DEFAULT text-white'
              : 'border-neutral-300 text-neutral-600 hover:bg-neutral-100 dark:border-neutral-700 dark:text-neutral-300 dark:hover:bg-neutral-800',
          )}
        >
          {exclusionsLabel}
        </button>
      )}

      {/* Year dropdown — pushed to right */}
      <select
        value={year}
        onChange={e => setYear(e.target.value)}
        className={cn(
          'ml-auto px-3 py-1.5 rounded-lg text-sm font-medium border transition-colors cursor-pointer',
          'border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900',
          'text-neutral-700 dark:text-neutral-300',
          'focus:outline-none focus:ring-2 focus:ring-accent-DEFAULT/30',
        )}
      >
        <option value="">{t('analyticsTrainingStats.records.allYears')}</option>
        {[thisYear, thisYear - 1, thisYear - 2].map(y => (
          <option key={y} value={String(y)}>
            {y}
          </option>
        ))}
      </select>
    </div>
  )
}

function RecordHeader() {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const { addToast } = useToast()
  const recalcMutation = useMutation({
    mutationFn: recalcBestEfforts,
    onSuccess: data => {
      if (data.status === 'already_running') {
        addToast({ type: 'info', title: t('records.toasts.recalcAlreadyRunning') })
      } else {
        addToast({
          type: 'success',
          title: t('records.toasts.recalcStarted'),
          message: t('records.toasts.recalcStartedMessage'),
        })
        queryClient.invalidateQueries({ queryKey: ['personal-records'] })
      }
    },
    onError: () => {
      addToast({ type: 'error', title: t('records.toasts.recalcFailed'), duration: 0 })
    },
  })

  return (
    <div className="flex items-center justify-between mb-6 pt-2">
      <div className="flex items-center gap-3">
        <div className="p-2 rounded-lg bg-yellow-100 dark:bg-yellow-900/30">
          <Trophy className="w-5 h-5 text-yellow-600 dark:text-yellow-400" />
        </div>
        <div>
          <h1 className="text-xl font-bold text-neutral-900 dark:text-neutral-100">{t('records.title')}</h1>
          <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('records.subtitle')}</p>
        </div>
      </div>
      <button
        onClick={() => recalcMutation.mutate()}
        disabled={recalcMutation.isPending}
        className={cn(
          'flex items-center gap-1.5 px-3 py-1.5 rounded-lg text-sm font-medium transition-colors',
          'text-neutral-600 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-100',
          'hover:bg-neutral-100 dark:hover:bg-neutral-800',
          recalcMutation.isPending && 'opacity-50 cursor-not-allowed',
        )}
        title={t('records.recalculateTitle')}
      >
        {recalcMutation.isPending ? <Spinner /> : <RotateCcw className="w-4 h-4" />}
        <span className="hidden sm:inline">{t('records.recalculate')}</span>
      </button>
    </div>
  )
}

function useSegmentRecords(mainCategory: MainCategory | null, subFilter: string | null) {
  const { t } = useTranslation()
  const {
    data: segmentPRsData,
    isLoading: loadingPersonal,
    isError,
    isFetching,
    refetch,
  } = useQuery({
    queryKey: ['segment-prs'],
    queryFn: fetchSegmentPRs,
    staleTime: 5 * 60 * 1000,
  })
  const segmentPRs = segmentPRsData?.efforts ?? []

  // Segment effort filter for detail mode — predicate based on (sport_type, sub_type)
  // so the (running, trail) pattern routes to running_trail without false positives.
  const segmentEffortFilter = useMemo(() => {
    if (!mainCategory) return undefined
    const groups = subFilter
      ? (SUB_FILTERS[mainCategory].find(f => f.key === subFilter)?.sportGroups ?? MAIN_CATEGORIES[mainCategory])
      : MAIN_CATEGORIES[mainCategory]
    return (effort: { sport_type: string; sub_type?: string }) => groups.some(g => matchesSportGroup(g, effort))
  }, [mainCategory, subFilter])

  if (isError && !segmentPRsData) {
    return {
      isLoading: false,
      section: (
        <div role="alert" className="rounded-xl border border-neutral-200 dark:border-neutral-800 px-5 py-4 text-sm">
          <h3 className="font-semibold">{t('records.segments.title')}</h3>
          <p className="mt-1 text-neutral-600 dark:text-neutral-400">{t('common.viewLoadError')}</p>
          <button
            type="button"
            disabled={isFetching}
            onClick={() => refetch()}
            className="mt-2 cursor-pointer text-accent-DEFAULT hover:underline disabled:opacity-50"
          >
            {t('common.retry')}
          </button>
        </div>
      ),
    }
  }

  // The section appears with the first own time, whatever the sport filter:
  // the top places load only when their tab is opened, and a tab says itself
  // that nothing matches the filter.
  return {
    isLoading: loadingPersonal,
    section:
      segmentPRs.length > 0 ? <SegmentSection personalPRs={segmentPRs} effortFilter={segmentEffortFilter} /> : null,
  }
}

// ── Main Tab ──────────────────────────────────────────────────────────────

export default function PersonalRecordsTab() {
  const { i18n, t } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)

  // ── Chart expansion state (PR progression timeline) ─────────────────────
  // Only one category chart open at a time; null = none.
  const [chartExpandedCategory, setChartExpandedCategory] = useState<string | null>(null)

  const handleChartToggle = (category: string) => {
    setChartExpandedCategory(prev => (prev === category ? null : category))
  }

  const filters = useRecordFilters()
  const { mainCategory, subFilter, year, categoryTab, setMainCategory, setSubFilter, setCategoryTab } = filters
  const subFilters = useMemo(
    () => (mainCategory ? getSubFilters(mainCategory, language) : []),
    [mainCategory, language],
  )

  // ── Queries ───────────────────────────────────────────────────────────────
  const queryKey = ['personal-records', year]

  const {
    data: allRecords = [],
    isLoading,
    isError,
  } = useQuery({
    queryKey,
    queryFn: () => fetchPersonalRecords({ year: year || undefined }),
    staleTime: 2 * 60 * 1000,
  })

  const segments = useSegmentRecords(mainCategory, subFilter)

  // ── Filtered records ──────────────────────────────────────────────────────
  const filteredRecords = useMemo(() => {
    let filtered = allRecords
    if (mainCategory) {
      const groups = MAIN_CATEGORIES[mainCategory]
      filtered = filtered.filter(r => groups.includes(r.sport_group))
    }
    if (subFilter && mainCategory) {
      const sf = SUB_FILTERS[mainCategory].find(f => f.key === subFilter)
      if (sf) filtered = filtered.filter(r => sf.sportGroups.includes(r.sport_group))
    }
    return filtered
  }, [allRecords, mainCategory, subFilter])

  // Category tab splits
  const distRecords = useMemo(
    () => filteredRecords.filter(r => r.category.startsWith(CATEGORY_PREFIXES.dist)),
    [filteredRecords],
  )
  const elevRecords = useMemo(
    () => filteredRecords.filter(r => r.category.startsWith(CATEGORY_PREFIXES.elev)),
    [filteredRecords],
  )
  const powerRecords = useMemo(
    () => filteredRecords.filter(r => r.category.startsWith(CATEGORY_PREFIXES.power)),
    [filteredRecords],
  )
  const supRecords = useMemo(
    () => filteredRecords.filter(r => r.category.startsWith(CATEGORY_PREFIXES.sup)),
    [filteredRecords],
  )

  const recordTabs = [
    { value: 'distanz', label: t('records.tabs.distance'), records: distRecords },
    { value: 'hoehenmeter', label: t('records.tabs.elevation'), records: elevRecords },
    { value: 'leistung', label: t('records.tabs.power'), records: powerRecords },
  ]

  const categories = MAIN_CATEGORY_ORDER.filter(cat =>
    allRecords.some(r => MAIN_CATEGORIES[cat].includes(r.sport_group)),
  )
  const { exclusionsLabel, exclusionsPanel } = useRecordExclusions()
  const recordsReady = !isLoading && !isError && allRecords.length > 0
  // A sport tab may disappear once its last record has been excluded.
  const hasSportTabs = mainCategory !== null && recordsReady
  const showingExclusions = !hasSportTabs && categoryTab === 'ausgeschlossen'

  const categoryColor = useCategoryColor()

  // Power series for detail mode
  const detailPowerSeries = useMemo(() => {
    if (!mainCategory) return []
    const groups = POWER_CURVE_GROUPS[mainCategory]
    if (!groups) return []
    return [
      {
        name: getMainCategoryLabel(mainCategory, language),
        color: categoryColor(mainCategory, groups),
        sportGroups: groups,
      },
    ]
  }, [mainCategory, language, categoryColor])

  const overviewPowerSeries = useMemo(() => {
    return MAIN_CATEGORY_ORDER.filter(category => POWER_CURVE_GROUPS[category]?.length).map(category => ({
      name: getMainCategoryLabel(category, language),
      color: categoryColor(category, POWER_CURVE_GROUPS[category]),
      sportGroups: POWER_CURVE_GROUPS[category]!,
    }))
  }, [language, categoryColor])

  // ── Render ────────────────────────────────────────────────────────────────
  return (
    <div className="space-y-0">
      <RecordHeader />
      <RecordNavigation
        filters={filters}
        categories={categories}
        hasSportTabs={hasSportTabs}
        showingExclusions={showingExclusions}
        exclusionsLabel={exclusionsLabel}
      />
      {!showingExclusions && (
        <RecordStatus
          isLoading={isLoading || (!isError && !recordsReady && segments.isLoading)}
          isError={isError}
          isEmpty={!recordsReady && !segments.section}
        />
      )}
      {!recordsReady && !showingExclusions && segments.section}
      {showingExclusions && exclusionsPanel}

      {/* ── OVERVIEW MODE (mainCategory === null) ── */}
      {recordsReady && !showingExclusions && mainCategory === null && (
        <div className="space-y-6">
          <HighlightBanner records={allRecords} language={language} />

          <PowerDurationChart records={allRecords} series={overviewPowerSeries} language={language} />

          {categories.map(cat => {
            const catRecords = allRecords.filter(r => MAIN_CATEGORIES[cat].includes(r.sport_group))
            return (
              <SportCard
                key={cat}
                mainCategory={cat}
                records={catRecords}
                color={categoryColor(cat)}
                onNavigate={() => setMainCategory(cat)}
                language={language}
              />
            )
          })}

          {segments.section}
        </div>
      )}

      {/* ── DETAIL MODE (mainCategory !== null) ── */}
      {recordsReady && hasSportTabs && (
        <div className="space-y-5">
          {/* Sub-filter pills */}
          {subFilters.length > 0 && (
            <SubFilterPills filters={subFilters} activeKey={subFilter} onChange={setSubFilter} />
          )}

          {/* Superlative banner for this category */}
          <SuperlativeBar records={filteredRecords} language={language} />

          {/* Category tabs */}
          <Tabs value={categoryTab} onValueChange={setCategoryTab}>
            <TabsList className="w-full justify-start overflow-x-auto flex-nowrap gap-0">
              {recordTabs.map(({ value, label, records }) => (
                <TabsTrigger key={value} value={value} disabled={records.length === 0}>
                  {label}
                  {records.length > 0 && (
                    <span className="ml-1.5 text-xs opacity-60">({new Set(records.map(r => r.category)).size})</span>
                  )}
                </TabsTrigger>
              ))}
              <TabsTrigger value="segmente">{t('records.tabs.segments')}</TabsTrigger>
              <TabsTrigger value="ausgeschlossen">{exclusionsLabel}</TabsTrigger>
            </TabsList>

            {recordTabs.map(({ value, records }) => (
              <TabsContent key={value} value={value} className="mt-5 space-y-5">
                {records.length === 0 ? (
                  <EmptyTabState />
                ) : (
                  <>
                    <CategoryGrid records={records} language={language} />
                    <DetailTable
                      records={records}
                      sportGroup={records[0]?.sport_group}
                      chartExpandedCategory={chartExpandedCategory}
                      onChartToggle={handleChartToggle}
                      renderChart={(cat, sg) => (
                        <PRProgressionChart
                          category={cat}
                          sportGroup={sg}
                          isExpanded={chartExpandedCategory === cat}
                          language={language}
                        />
                      )}
                      language={language}
                    />
                    {value === 'leistung' && detailPowerSeries.length > 0 && (
                      <PowerDurationChart records={filteredRecords} series={detailPowerSeries} language={language} />
                    )}
                  </>
                )}
              </TabsContent>
            ))}

            {/* Segmente tab */}
            <TabsContent value="segmente" className="mt-5">
              {segments.section ??
                (segments.isLoading ? (
                  <Spinner />
                ) : (
                  <EmptyTabState message={t('records.emptyStates.noSegmentRecords')} />
                ))}
            </TabsContent>

            {/* Ausgeschlossen tab */}
            <TabsContent value="ausgeschlossen" className="mt-5">
              {exclusionsPanel}
            </TabsContent>
          </Tabs>

          {/* Superlative tab — shown below tabs when viewing dist/elev/leistung */}
          {(categoryTab === 'distanz' || categoryTab === 'hoehenmeter') && supRecords.length > 0 && (
            <div className="space-y-2">
              <h3 className="text-xs font-semibold uppercase tracking-wider text-neutral-500 dark:text-neutral-600">
                {t('records.sections.superlatives')}
              </h3>
              <DetailTable records={supRecords} language={language} />
            </div>
          )}

          {/* Power duration curve for this sport */}
          {detailPowerSeries.length > 0 && categoryTab !== 'leistung' && (
            <PowerDurationChart records={filteredRecords} series={detailPowerSeries} language={language} />
          )}

          {/* Segment top performances for this sport */}
          {categoryTab !== 'segmente' && segments.section}
        </div>
      )}
    </div>
  )
}

// ── Small helper ───────────────────────────────────────────────────────────

function EmptyTabState({ message }: { message?: string }) {
  const { t } = useTranslation()
  return (
    <div className="flex flex-col items-center justify-center py-12 gap-3 text-neutral-400 dark:text-neutral-500">
      <Trophy className="w-8 h-8 opacity-30" />
      <p className="text-sm">{message ?? t('records.emptyStates.noData')}</p>
    </div>
  )
}
