import { useTranslation } from 'react-i18next'
import { useNavigate } from 'react-router-dom'
import type { ExportFormat } from '@/api/activities'
import type { Activity } from '@/api/types'
import ValueReviewBulkBar from '@/components/ValueReviewBulkBar'
import { displayActivityTitle } from '@/lib/activityTitle'
import { ZipDropdown } from './ActivityExportMenus'
import type { OpenTabsItem } from './OpenTabsDialog'

interface ActivitySelectionBarProps {
  activities: Activity[]
  selectedIds: Set<string>
  valueReviewOpen: boolean
  clearSelection: () => void
  zipLoading: boolean
  onDownload: (ids: string[], format: ExportFormat) => void
  onOpenTabs: (items: OpenTabsItem[]) => void
  onGroup: (ids: string[]) => void
  onRecompute: (ids: string[]) => void
  onDelete: (ids: string[]) => void
}

export function ActivitySelectionBar({
  activities,
  selectedIds,
  valueReviewOpen,
  clearSelection,
  zipLoading,
  onDownload,
  onOpenTabs,
  onGroup,
  onRecompute,
  onDelete,
}: ActivitySelectionBarProps) {
  const { t } = useTranslation()
  const navigate = useNavigate()
  // The selection bar offers formats (with the original's own) only for one
  // selected activity; several download as one ZIP of their originals.
  const singleSelected = selectedIds.size === 1 ? activities.find(a => selectedIds.has(a.id)) : undefined

  return (
    <>
      {/* Value check decisions for every open entry; only with the open-review
          filter and without a selection (with one they join the selection bar). */}
      {valueReviewOpen && selectedIds.size === 0 && <ValueReviewBulkBar selectedIds={[]} />}

      {/* Bulk action bar. */}
      {selectedIds.size > 0 && (
        <div
          className={`sticky bottom-0 z-20 bg-white dark:bg-neutral-900 border-t border-neutral-200 dark:border-neutral-800 px-4 py-3 flex items-center gap-3 shadow-[0_-4px_12px_rgba(0,0,0,0.08)]${valueReviewOpen ? ' flex-wrap' : ''}`}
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
              onOpenTabs([...selectedIds].map(id => ({ id, title: actMap.get(id) ?? null })))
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
            onDownload={onDownload}
            showFormats={!!singleSelected && singleSelected.sport_type !== 'multisport'}
          />
          <button
            onClick={() => onGroup([...selectedIds])}
            className="text-xs px-3 py-1.5 rounded-lg border border-neutral-200 dark:border-neutral-700 hover:bg-neutral-50 dark:hover:bg-neutral-800 cursor-pointer"
          >
            {t('activities.selectionBar.group')}
          </button>
          <button
            onClick={() => onRecompute([...selectedIds])}
            className="text-xs px-3 py-1.5 rounded-lg border border-neutral-200 dark:border-neutral-700 hover:bg-neutral-50 dark:hover:bg-neutral-800 cursor-pointer"
          >
            {t('activities.selectionBar.recompute')}
          </button>
          <button
            onClick={() => onDelete([...selectedIds])}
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
          {valueReviewOpen && <ValueReviewBulkBar embedded selectedIds={[...selectedIds]} onDone={clearSelection} />}
        </div>
      )}
    </>
  )
}
