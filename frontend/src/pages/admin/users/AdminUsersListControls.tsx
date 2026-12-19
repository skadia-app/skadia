import { useTranslation } from 'react-i18next'
import { Search, Plus } from 'lucide-react'

export function AdminUsersFilters({
  searchInput,
  statusFilter,
  handleSearchChange,
  handleStatusChange,
  onCreate,
}: {
  searchInput: string
  statusFilter: string
  handleSearchChange: (value: string) => void
  handleStatusChange: (value: string) => void
  onCreate: () => void
}) {
  const { t } = useTranslation()
  return (
    <div className="flex flex-wrap items-end gap-3 rounded-lg border border-neutral-200 bg-neutral-50 p-4 dark:border-neutral-700 dark:bg-neutral-900">
      {/* Create button */}
      <div className="flex flex-col gap-1">
        <label className="text-xs font-medium text-neutral-500">&nbsp;</label>
        <button
          onClick={onCreate}
          className="flex cursor-pointer items-center gap-2 h-9 rounded-lg bg-accent-DEFAULT px-4 text-sm font-medium text-white hover:bg-accent-600 transition-colors"
        >
          <Plus className="h-4 w-4" />
          {t('adminUsers.create.submit')}
        </button>
      </div>
      {/* Search */}
      <div className="flex flex-col gap-1 flex-1 min-w-[200px]">
        <label className="text-xs font-medium text-neutral-500">{t('adminUsers.filters.search')}</label>
        <div className="relative">
          <Search className="absolute left-2.5 top-1/2 h-4 w-4 -translate-y-1/2 text-neutral-400" />
          <input
            type="text"
            value={searchInput}
            onChange={e => handleSearchChange(e.target.value)}
            placeholder={t('adminUsers.filters.searchPlaceholder')}
            className="h-9 w-full rounded border border-neutral-300 bg-white pl-9 pr-3 text-sm dark:border-neutral-600 dark:bg-neutral-800"
          />
        </div>
      </div>

      {/* Status filter */}
      <div className="flex flex-col gap-1">
        <label className="text-xs font-medium text-neutral-500">{t('adminUsers.table.status')}</label>
        <select
          value={statusFilter}
          onChange={e => handleStatusChange(e.target.value)}
          className="h-9 rounded border border-neutral-300 bg-white px-2 text-sm dark:border-neutral-600 dark:bg-neutral-800"
        >
          <option value="active">{t('adminUsers.status.active')}</option>
          <option value="inactive">{t('adminUsers.status.inactive')}</option>
          <option value="pending">{t('adminUsers.status.pending')}</option>
          <option value="deleted">{t('adminUsers.status.deleted')}</option>
          <option value="all">{t('adminUsers.status.all')}</option>
        </select>
      </div>
    </div>
  )
}

export function AdminUsersPagination({
  total,
  currentPage,
  totalPages,
  rangeStart,
  rangeEnd,
  hasPrevious,
  hasNext,
  previousPage,
  nextPage,
}: {
  total: number
  currentPage: number
  totalPages: number
  rangeStart: number
  rangeEnd: number
  hasPrevious: boolean
  hasNext: boolean
  previousPage: () => void
  nextPage: () => void
}) {
  const { t } = useTranslation()
  return (
    <div className="flex items-center justify-between text-sm text-neutral-600 dark:text-neutral-400">
      <span>
        {total > 0
          ? t('adminUsers.pagination.range', { start: rangeStart, end: rangeEnd, total })
          : t('adminUsers.pagination.none')}
      </span>
      <div className="flex items-center gap-2">
        <button
          onClick={previousPage}
          disabled={!hasPrevious}
          className="cursor-pointer rounded-lg border border-neutral-300 px-3 py-1 hover:bg-neutral-100 disabled:cursor-not-allowed disabled:opacity-40 dark:border-neutral-600 dark:hover:bg-neutral-800"
        >
          {t('common.back')}
        </button>
        <span>{t('adminUsers.pagination.page', { current: currentPage, total: totalPages })}</span>
        <button
          onClick={nextPage}
          disabled={!hasNext}
          className="cursor-pointer rounded-lg border border-neutral-300 px-3 py-1 hover:bg-neutral-100 disabled:cursor-not-allowed disabled:opacity-40 dark:border-neutral-600 dark:hover:bg-neutral-800"
        >
          {t('common.next')}
        </button>
      </div>
    </div>
  )
}
