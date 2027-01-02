import { format } from 'date-fns'
import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import ActivityFilters from '@/components/ActivityFilters'
import { LoadFailed } from '@/components/gear/workshop/readState'
import { Pill } from '@/components/ui/Pill'
import type { useActivitiesListing } from './useActivitiesListing'
import { fmtNumber } from '@/lib/format'

const PAGE_SIZES = [20, 50, 100] as const

type Listing = ReturnType<typeof useActivitiesListing>

interface ActivityListHeaderProps {
  listing: Pick<
    Listing,
    | 'activities'
    | 'total'
    | 'openCaseCount'
    | 'isFetching'
    | 'searchInput'
    | 'handleSearchChange'
    | 'filters'
    | 'setFilters'
    | 'isDateJumpEnabled'
    | 'jumpDate'
    | 'handleJumpDateChange'
    | 'resetDateJump'
    | 'onPageSizeChange'
    | 'pageSize'
    | 'isInfinite'
  >
}

export function ActivityListHeader({ listing }: ActivityListHeaderProps) {
  const { t, i18n } = useTranslation()
  const {
    activities,
    total,
    openCaseCount,
    isFetching,
    searchInput,
    handleSearchChange,
    filters,
    setFilters,
    isDateJumpEnabled,
    jumpDate,
    handleJumpDateChange,
    resetDateJump,
    onPageSizeChange,
    pageSize,
    isInfinite,
  } = listing
  return (
    <div className="flex flex-wrap items-center justify-between gap-3 mb-4">
      <div className="flex flex-wrap items-center gap-3">
        <h1 className="text-2xl font-semibold text-neutral-900 dark:text-neutral-100">{t('activities.page.title')}</h1>
        {total != null && (
          <span className="text-sm text-neutral-400">
            {t('activities.page.total', { total: fmtNumber(total, {}, i18n.language) })}
          </span>
        )}
        {openCaseCount > 0 && (
          <Link to="/workshop/fusion" title={t('recordingCards.tooltip', { count: openCaseCount })}>
            {/* active={false} (default): notification badge, not user selection.
                  Appearance is className-only, avoiding accent-border conflicts. */}
            <Pill
              as="span"
              size="sm"
              leftSlot={<span className="w-1.5 h-1.5 rounded-full bg-orange-500 inline-block" />}
              className="whitespace-nowrap bg-orange-100 text-orange-700 hover:bg-orange-200 dark:bg-orange-900/30 dark:text-orange-400 dark:hover:bg-orange-900/50 transition-colors"
            >
              {t('activities.page.fusionCandidates', {
                count: openCaseCount,
                displayCount: fmtNumber(openCaseCount),
              })}
            </Pill>
          </Link>
        )}
      </div>

      {/* On a phone this row, not the filter button, sets the edges of the filter panel. */}
      <div className="relative flex flex-wrap items-center gap-x-4 gap-y-3">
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
  )
}

interface ActivityListSentinelProps {
  listing: Pick<
    Listing,
    | 'activities'
    | 'hasNextPage'
    | 'isFetching'
    | 'isFetchingNextPage'
    | 'loadFailed'
    | 'retryLoad'
    | 'sentinelRef'
    | 'showsPreviousList'
    | 'total'
  >
}

export function ActivityListSentinel({ listing }: ActivityListSentinelProps) {
  const { t, i18n } = useTranslation()
  const {
    activities,
    hasNextPage,
    isFetching,
    isFetchingNextPage,
    loadFailed,
    retryLoad,
    sentinelRef,
    showsPreviousList,
    total,
  } = listing
  return (
    <div ref={sentinelRef} className="flex justify-center py-6">
      {isFetchingNextPage && (
        <span className="text-sm text-neutral-400">{t('activities.infiniteScroll.loadingMore')}</span>
      )}
      {loadFailed && !isFetching && activities.length > 0 && (
        <LoadFailed onRetry={retryLoad} text={t('activities.page.loadFailed')} />
      )}
      {!hasNextPage && !loadFailed && !showsPreviousList && activities.length > 0 && (
        <span className="text-sm text-neutral-400">
          {t('activities.infiniteScroll.allLoaded', {
            total: total == null ? undefined : fmtNumber(total, {}, i18n.language),
          })}
        </span>
      )}
    </div>
  )
}

interface ActivityListPaginationProps {
  listing: Pick<
    Listing,
    | 'activities'
    | 'isFetching'
    | 'loadFailed'
    | 'retryLoad'
    | 'failedJumpPage'
    | 'retryJump'
    | 'goToPage'
    | 'pageIndex'
    | 'isJumping'
    | 'maxNavigablePage'
    | 'pageInput'
    | 'setPageInput'
    | 'submitPageInput'
    | 'totalPages'
    | 'nextPageDisabled'
  >
}

export function ActivityListPagination({ listing }: ActivityListPaginationProps) {
  const { t } = useTranslation()
  const {
    activities,
    isFetching,
    loadFailed,
    retryLoad,
    failedJumpPage,
    retryJump,
    goToPage,
    pageIndex,
    isJumping,
    maxNavigablePage,
    pageInput,
    setPageInput,
    submitPageInput,
    totalPages,
    nextPageDisabled,
  } = listing
  return (
    <>
      {loadFailed && !isFetching && activities.length > 0 && (
        <LoadFailed onRetry={retryLoad} text={t('activities.page.loadFailed')} className="mt-4 justify-center" />
      )}
      {/* Without rows the table already says what is wrong. */}
      {failedJumpPage !== null && !loadFailed && activities.length > 0 && (
        <LoadFailed
          onRetry={retryJump}
          text={t('activities.pagination.jumpFailed', { page: failedJumpPage })}
          className="mt-4 justify-center"
        />
      )}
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
          disabled={nextPageDisabled}
          className="px-4 py-2 text-sm rounded-lg border border-neutral-200 dark:border-neutral-700
                       text-neutral-600 dark:text-neutral-300
                       hover:bg-neutral-50 dark:hover:bg-neutral-800
                       disabled:opacity-30 disabled:cursor-not-allowed cursor-pointer transition-colors"
        >
          {t('activities.pagination.next')} →
        </button>
      </div>
    </>
  )
}
