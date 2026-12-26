import { useCallback, useMemo, useState } from 'react'
import { Link, useSearchParams } from 'react-router-dom'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { Trophy, RotateCcw } from 'lucide-react'
import { Tabs, TabsList, TabsTrigger, TabsContent } from '@/components/ui/tabs'
import {
  fetchPersonalRecords,
  fetchExclusions,
  removeExclusion,
  recalcBestEfforts,
  type BestEffortExclusion,
} from '@/api/bestEfforts'
import { fetchSegmentPRs, fetchGlobalTopSegmentPRs } from '@/api/segments'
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
  type MainCategory,
} from '@/lib/recordsConstants'
import { useSportColor } from '@/lib/globalSportSettings'
import { singleSportColor } from '@/lib/sportGroupColors'
import { GENERATED_RECORD_MATCH_RULES } from '@/lib/generatedRecordProjections'
import { yearOf } from '@/lib/accountDay'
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

type ExcludedEntry = Pick<BestEffortExclusion, 'activity_id' | 'category'>

interface ExcludedListProps {
  excluded: ExcludedEntry[]
  onReinclude: (activityId: string, category: string) => void
  reincludingKey: string | null
}

function ExcludedList({ excluded, onReinclude, reincludingKey }: ExcludedListProps) {
  const { t } = useTranslation()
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
        const isProcessing = reincludingKey === key
        return (
          <div key={key} className="flex items-center gap-3 px-4 py-3">
            <div className="flex-1 min-w-0">
              <Link
                to={`/activities/${entry.activity_id}`}
                className="text-sm text-neutral-700 dark:text-neutral-300 hover:text-accent-DEFAULT transition-colors"
              >
                {t('records.excluded.activityShort', { id: entry.activity_id.slice(0, 8) })}
              </Link>
              <span className="ml-2 text-xs text-neutral-400">{getCategoryLabel(entry.category)}</span>
            </div>
            <button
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

// ── Main Tab ──────────────────────────────────────────────────────────────

export default function PersonalRecordsTab() {
  const queryClient = useQueryClient()
  const { addToast } = useToast()
  const { i18n, t } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)

  // ── Chart expansion state (PR progression timeline) ─────────────────────
  // Only one category chart open at a time; null = none.
  const [chartExpandedCategory, setChartExpandedCategory] = useState<string | null>(null)

  const handleChartToggle = (category: string) => {
    setChartExpandedCategory(prev => (prev === category ? null : category))
  }

  // ── URL state ────────────────────────────────────────────────────────────
  const [searchParams, setSearchParams] = useSearchParams()
  const mainCategory = (searchParams.get('sport') as MainCategory) ?? null
  const rawSubFilter = searchParams.get('sub') ?? null
  const year = searchParams.get('year') ?? ''
  const thisYear = yearOf(useAccountToday())
  const categoryTab = searchParams.get('tab') ?? 'distanz'

  const subFilter = useMemo(() => {
    if (!mainCategory || !rawSubFilter) return null
    const filters = SUB_FILTERS[mainCategory]
    const byKey = filters.find(filter => filter.key === rawSubFilter)
    if (byKey) return byKey.key
    return filters.find(filter => filter.label === rawSubFilter)?.key ?? null
  }, [mainCategory, rawSubFilter])

  const subFilters = useMemo(
    () => (mainCategory ? getSubFilters(mainCategory, language) : []),
    [mainCategory, language],
  )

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

  const { data: excluded = [] } = useQuery({
    queryKey: ['best-effort-exclusions'],
    queryFn: fetchExclusions,
    staleTime: 60 * 1000,
  })

  const { data: segmentPRsData } = useQuery({
    queryKey: ['segment-prs'],
    queryFn: fetchSegmentPRs,
    staleTime: 5 * 60 * 1000,
  })
  const segmentPRs = segmentPRsData?.efforts ?? []

  const { data: globalTopData } = useQuery({
    queryKey: ['segment-prs-global-top'],
    queryFn: fetchGlobalTopSegmentPRs,
    staleTime: 5 * 60 * 1000,
  })
  const globalTopEfforts = globalTopData?.efforts ?? []

  // ── Mutations ─────────────────────────────────────────────────────────────
  const reincludeMutation = useMutation({
    mutationFn: ({ activityId, category }: { activityId: string; category: string }) =>
      removeExclusion(activityId, category),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey })
      queryClient.invalidateQueries({ queryKey: ['best-effort-exclusions'] })
      addToast({ type: 'success', title: t('records.toasts.reincluded') })
    },
    onError: () => {
      addToast({
        type: 'error',
        title: t('records.toasts.reincludeErrorTitle'),
        message: t('records.toasts.reincludeErrorMessage'),
      })
    },
  })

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

  const handleReinclude = (activityId: string, category: string) => {
    reincludeMutation.mutate({ activityId, category })
  }

  // Segment effort filter for detail mode — predicate based on (sport_type, sub_type)
  // so the (running, trail) pattern routes to running_trail without false positives.
  const segmentEffortFilter = useMemo(() => {
    if (!mainCategory) return undefined
    const groups = subFilter
      ? (SUB_FILTERS[mainCategory].find(f => f.key === subFilter)?.sportGroups ?? MAIN_CATEGORIES[mainCategory])
      : MAIN_CATEGORIES[mainCategory]
    return (effort: { sport_type: string; sub_type?: string }) => groups.some(g => matchesSportGroup(g, effort))
  }, [mainCategory, subFilter])

  const getSportColor = useSportColor()
  const categoryColor = useCallback(
    (category: MainCategory, groups = MAIN_CATEGORIES[category], fallback = MAIN_CATEGORY_COLORS[category]) =>
      singleSportColor(
        GENERATED_RECORD_MATCH_RULES.filter(rule => groups.includes(rule.recordGroup)),
        getSportColor,
        fallback,
      ),
    [getSportColor],
  )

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
      {/* Header */}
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
          <RotateCcw className={cn('w-4 h-4', recalcMutation.isPending && 'animate-spin')} />
          <span className="hidden sm:inline">{t('records.recalculate')}</span>
        </button>
      </div>

      {/* Sport tabs + Year dropdown */}
      <div className="flex items-center gap-2 mb-5 flex-wrap">
        {/* Alle tab */}
        <button
          onClick={() => setMainCategory(null)}
          className={cn(
            'flex items-center gap-1.5 px-3 py-1.5 rounded-full text-sm font-medium transition-colors border',
            mainCategory === null
              ? 'bg-orange-500 text-white border-orange-500'
              : 'bg-transparent text-neutral-600 dark:text-neutral-400 border-neutral-300 dark:border-neutral-700 hover:border-neutral-400 dark:hover:border-neutral-500 hover:text-neutral-800 dark:hover:text-neutral-200',
          )}
        >
          {t('common.all')}
        </button>

        {/* Per-sport tabs */}
        {MAIN_CATEGORY_ORDER.filter(cat => allRecords.some(r => MAIN_CATEGORIES[cat].includes(r.sport_group))).map(
          cat => (
            <button
              key={cat}
              onClick={() => setMainCategory(cat)}
              className={cn(
                'flex items-center gap-1.5 px-3 py-1.5 rounded-full text-sm font-medium transition-colors border',
                mainCategory === cat
                  ? 'bg-orange-500 text-white border-orange-500'
                  : 'bg-transparent text-neutral-600 dark:text-neutral-400 border-neutral-300 dark:border-neutral-700 hover:border-neutral-400 dark:hover:border-neutral-500 hover:text-neutral-800 dark:hover:text-neutral-200',
              )}
            >
              <span
                className={cn(
                  'w-2 h-2 rounded-full shrink-0',
                  mainCategory === cat && 'ring-1 ring-inset ring-current',
                )}
                style={{
                  backgroundColor: categoryColor(cat, MAIN_CATEGORIES[cat], mainCategory === cat ? 'white' : undefined),
                }}
              />
              {getMainCategoryLabel(cat, language)}
            </button>
          ),
        )}

        {/* Year dropdown — pushed to right */}
        <select
          value={year}
          onChange={e => setYear(e.target.value)}
          className={cn(
            'ml-auto px-3 py-1.5 rounded-lg text-sm font-medium border transition-colors cursor-pointer',
            'border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900',
            'text-neutral-700 dark:text-neutral-300',
            'focus:outline-none focus:ring-2 focus:ring-orange-500/30',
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

      {/* Loading state */}
      {isLoading && (
        <div className="flex items-center justify-center py-16 text-sm text-neutral-400">
          <div className="h-6 w-6 animate-spin rounded-full border-2 border-neutral-300 border-t-orange-500 mr-3" />
          {t('records.loading')}
        </div>
      )}

      {/* Error state */}
      {isError && !isLoading && (
        <div className="flex items-center justify-center py-12 text-sm text-rose-500 dark:text-rose-400">
          {t('records.loadError')}
        </div>
      )}

      {/* Empty state */}
      {!isLoading && !isError && allRecords.length === 0 && (
        <div className="flex flex-col items-center justify-center py-16 gap-3 text-neutral-400 dark:text-neutral-500">
          <Trophy className="w-10 h-10 opacity-30" />
          <p className="text-sm">{t('records.empty')}</p>
        </div>
      )}

      {/* ── OVERVIEW MODE (mainCategory === null) ── */}
      {!isLoading && !isError && allRecords.length > 0 && mainCategory === null && (
        <div className="space-y-6">
          <HighlightBanner records={allRecords} language={language} />

          <PowerDurationChart records={allRecords} series={overviewPowerSeries} language={language} />

          {MAIN_CATEGORY_ORDER.filter(cat => allRecords.some(r => MAIN_CATEGORIES[cat].includes(r.sport_group))).map(
            cat => {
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
            },
          )}

          <SegmentSection personalPRs={segmentPRs} globalTop={globalTopEfforts} />
        </div>
      )}

      {/* ── DETAIL MODE (mainCategory !== null) ── */}
      {!isLoading && !isError && allRecords.length > 0 && mainCategory !== null && (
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
              <TabsTrigger value="distanz" disabled={distRecords.length === 0}>
                {t('records.tabs.distance')}
                {distRecords.length > 0 && (
                  <span className="ml-1.5 text-xs opacity-60">({new Set(distRecords.map(r => r.category)).size})</span>
                )}
              </TabsTrigger>
              <TabsTrigger value="hoehenmeter" disabled={elevRecords.length === 0}>
                {t('records.tabs.elevation')}
                {elevRecords.length > 0 && (
                  <span className="ml-1.5 text-xs opacity-60">({new Set(elevRecords.map(r => r.category)).size})</span>
                )}
              </TabsTrigger>
              <TabsTrigger value="leistung" disabled={powerRecords.length === 0}>
                {t('records.tabs.power')}
                {powerRecords.length > 0 && (
                  <span className="ml-1.5 text-xs opacity-60">({new Set(powerRecords.map(r => r.category)).size})</span>
                )}
              </TabsTrigger>
              <TabsTrigger value="segmente">{t('records.tabs.segments')}</TabsTrigger>
              <TabsTrigger value="ausgeschlossen">
                {t('records.tabs.excluded')}
                {excluded.length > 0 && <span className="ml-1.5 text-xs opacity-60">({excluded.length})</span>}
              </TabsTrigger>
            </TabsList>

            {/* Distance tab */}
            <TabsContent value="distanz" className="mt-5 space-y-5">
              {distRecords.length === 0 ? (
                <EmptyTabState />
              ) : (
                <>
                  <CategoryGrid records={distRecords} language={language} />
                  <DetailTable
                    records={distRecords}
                    sportGroup={distRecords[0]?.sport_group}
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
                </>
              )}
            </TabsContent>

            {/* Elevation tab */}
            <TabsContent value="hoehenmeter" className="mt-5 space-y-5">
              {elevRecords.length === 0 ? (
                <EmptyTabState />
              ) : (
                <>
                  <CategoryGrid records={elevRecords} language={language} />
                  <DetailTable
                    records={elevRecords}
                    sportGroup={elevRecords[0]?.sport_group}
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
                </>
              )}
            </TabsContent>

            {/* Power tab */}
            <TabsContent value="leistung" className="mt-5 space-y-5">
              {powerRecords.length === 0 ? (
                <EmptyTabState />
              ) : (
                <>
                  <CategoryGrid records={powerRecords} language={language} />
                  <DetailTable
                    records={powerRecords}
                    sportGroup={powerRecords[0]?.sport_group}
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
                  {detailPowerSeries.length > 0 && (
                    <PowerDurationChart records={filteredRecords} series={detailPowerSeries} language={language} />
                  )}
                </>
              )}
            </TabsContent>

            {/* Segmente tab */}
            <TabsContent value="segmente" className="mt-5">
              <SegmentSection
                personalPRs={segmentPRs}
                globalTop={globalTopEfforts}
                effortFilter={segmentEffortFilter}
              />
              {segmentPRs.length === 0 && globalTopEfforts.length === 0 && (
                <EmptyTabState message={t('records.emptyStates.noSegmentRecords')} />
              )}
            </TabsContent>

            {/* Ausgeschlossen tab */}
            <TabsContent value="ausgeschlossen" className="mt-5">
              <div className="space-y-3">
                <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('records.excluded.description')}</p>
                <ExcludedList
                  excluded={excluded}
                  onReinclude={handleReinclude}
                  reincludingKey={
                    reincludeMutation.isPending
                      ? `${reincludeMutation.variables?.activityId}-${reincludeMutation.variables?.category}`
                      : null
                  }
                />
              </div>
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
          {categoryTab !== 'segmente' && (
            <SegmentSection personalPRs={segmentPRs} globalTop={globalTopEfforts} effortFilter={segmentEffortFilter} />
          )}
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
