import { useEffect, useRef } from 'react'
import type { CSSProperties } from 'react'
import { useTranslation } from 'react-i18next'
import { Pencil } from 'lucide-react'
import type { ExportFormat } from '@/api/activities'
import { ExportSubMenu, ZipSubMenu } from './ActivityExportMenus'
import type { OpenTabsItem } from './OpenTabsDialog'

// Context menu component.
export interface ContextMenuState {
  x: number
  y: number
  activityId: string
  activityTitle?: string | null
  sportType?: string
}

interface ContextMenuProps {
  state: ContextMenuState
  selectedIds: Set<string>
  zipLoading: boolean
  onClose: () => void
  onRecompute: (ids: string[]) => void
  onDelete: (ids: string[], title?: string | null) => void
  onZip: (ids: string[], format: ExportFormat) => void
  onOpenTabs: (items: OpenTabsItem[]) => void
  onQuickEdit: (activityId: string) => void
  onGroup: (ids: string[]) => void
  onUngroup: (id: string) => void
  originalFormat?: string | null
}

export function ActivityContextMenu({
  state,
  selectedIds,
  zipLoading,
  onClose,
  onRecompute,
  onDelete,
  onZip,
  onOpenTabs,
  onQuickEdit,
  onGroup,
  onUngroup,
  originalFormat,
}: ContextMenuProps) {
  const { t } = useTranslation()
  const menuRef = useRef<HTMLDivElement>(null)

  useEffect(() => {
    function handleClick() {
      onClose()
    }
    function handleKeyDown(e: KeyboardEvent) {
      if (e.key === 'Escape') onClose()
    }
    document.addEventListener('mousedown', handleClick)
    document.addEventListener('keydown', handleKeyDown)
    return () => {
      document.removeEventListener('mousedown', handleClick)
      document.removeEventListener('keydown', handleKeyDown)
    }
  }, [onClose])

  const style: CSSProperties = {
    position: 'fixed',
    top: state.y,
    left: state.x,
    zIndex: 9999,
  }

  const isMulti = selectedIds.size > 1 && selectedIds.has(state.activityId)
  const ids = isMulti ? [...selectedIds] : [state.activityId]
  const count = ids.length

  const menuClass =
    'bg-white dark:bg-neutral-800 border border-neutral-200 dark:border-neutral-700 rounded-lg shadow-lg py-1 min-w-[200px] text-sm'

  if (isMulti) {
    return (
      <div ref={menuRef} style={style} onMouseDown={e => e.stopPropagation()} className={menuClass}>
        <div className="px-3 py-2 text-xs text-neutral-400 dark:text-neutral-500 border-b border-neutral-100 dark:border-neutral-700 font-medium">
          {t('activities.contextMenu.selected', { count })}
        </div>
        <button
          onClick={() => {
            onOpenTabs(ids.map(id => ({ id, title: null })))
            onClose()
          }}
          className="w-full text-left px-3 py-2 text-sm flex items-center gap-2 text-neutral-700 dark:text-neutral-200 hover:bg-neutral-100 dark:hover:bg-neutral-700 transition-colors cursor-pointer"
        >
          <svg
            className="w-3.5 h-3.5 text-neutral-400"
            fill="none"
            viewBox="0 0 24 24"
            stroke="currentColor"
            strokeWidth={2}
          >
            <path
              strokeLinecap="round"
              strokeLinejoin="round"
              d="M10 6H6a2 2 0 00-2 2v10a2 2 0 002 2h10a2 2 0 002-2v-4M14 4h6m0 0v6m0-6L10 14"
            />
          </svg>
          {t('activities.contextMenu.openAllTabs')}
        </button>
        <ZipSubMenu ids={ids} onZip={onZip} onClose={onClose} zipLoading={zipLoading} />
        <button
          onClick={() => {
            onGroup(ids)
            onClose()
          }}
          className="w-full text-left px-3 py-2 text-sm flex items-center gap-2 text-neutral-700 dark:text-neutral-200 hover:bg-neutral-100 dark:hover:bg-neutral-700 transition-colors cursor-pointer"
        >
          <svg
            className="w-3.5 h-3.5 text-neutral-400"
            fill="none"
            viewBox="0 0 24 24"
            stroke="currentColor"
            strokeWidth={2}
          >
            <path strokeLinecap="round" strokeLinejoin="round" d="M13 10V3L4 14h7v7l9-11h-7z" />
          </svg>
          {t('activities.contextMenu.groupAsMultisport')}
        </button>
        <button
          onClick={() => {
            onRecompute(ids)
            onClose()
          }}
          className="w-full text-left px-3 py-2 text-sm flex items-center gap-2 text-neutral-700 dark:text-neutral-200 hover:bg-neutral-100 dark:hover:bg-neutral-700 transition-colors cursor-pointer"
        >
          <svg
            className="w-3.5 h-3.5 text-neutral-400"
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
          {t('activities.contextMenu.recompute')}
        </button>
        <div className="border-t border-neutral-100 dark:border-neutral-700 my-1" />
        <button
          onClick={() => {
            onDelete(ids)
            onClose()
          }}
          className="w-full text-left px-3 py-2 text-sm flex items-center gap-2 text-red-600 dark:text-red-400 hover:bg-red-50 dark:hover:bg-red-950/30 transition-colors cursor-pointer"
        >
          <svg className="w-3.5 h-3.5" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2}>
            <path
              strokeLinecap="round"
              strokeLinejoin="round"
              d="M19 7l-.867 12.142A2 2 0 0116.138 21H7.862a2 2 0 01-1.995-1.858L5 7m5 4v6m4-6v6m1-10V4a1 1 0 00-1-1h-4a1 1 0 00-1 1v3M4 7h16"
            />
          </svg>
          {t('activities.contextMenu.deleteSelected', { count })}
        </button>
      </div>
    )
  }

  // Single activity menu
  return (
    <div ref={menuRef} style={style} onMouseDown={e => e.stopPropagation()} className={menuClass}>
      <a
        href={`/activities/${state.activityId}`}
        target="_blank"
        rel="noopener noreferrer"
        onClick={onClose}
        className="flex items-center gap-2 px-3 py-2 text-neutral-700 dark:text-neutral-200 hover:bg-neutral-100 dark:hover:bg-neutral-700 transition-colors cursor-pointer no-underline"
      >
        <svg
          className="w-3.5 h-3.5 text-neutral-400"
          fill="none"
          viewBox="0 0 24 24"
          stroke="currentColor"
          strokeWidth={2}
        >
          <path
            strokeLinecap="round"
            strokeLinejoin="round"
            d="M10 6H6a2 2 0 00-2 2v10a2 2 0 002 2h10a2 2 0 002-2v-4M14 4h6m0 0v6m0-6L10 14"
          />
        </svg>
        {t('activities.contextMenu.openInNewTab')}
      </a>
      <button
        onClick={() => {
          onQuickEdit(state.activityId)
          onClose()
        }}
        className="w-full text-left px-3 py-2 text-sm flex items-center gap-2 text-neutral-700 dark:text-neutral-200 hover:bg-neutral-100 dark:hover:bg-neutral-700 transition-colors cursor-pointer"
      >
        <Pencil className="w-3.5 h-3.5 text-neutral-400" />
        {t('activities.contextMenu.quickEdit')}
      </button>
      <ExportSubMenu
        activityId={state.activityId}
        sportType={state.sportType ?? ''}
        originalFormat={originalFormat}
        onClose={onClose}
      />
      <button
        onClick={() => {
          onRecompute([state.activityId])
          onClose()
        }}
        className="w-full text-left px-3 py-2 text-sm flex items-center gap-2 text-neutral-700 dark:text-neutral-200 hover:bg-neutral-100 dark:hover:bg-neutral-700 transition-colors cursor-pointer"
      >
        <svg
          className="w-3.5 h-3.5 text-neutral-400"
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
        {t('activities.contextMenu.recompute')}
      </button>
      {state.sportType === 'multisport' && (
        <button
          onClick={() => {
            onUngroup(state.activityId)
            onClose()
          }}
          className="w-full text-left px-3 py-2 text-sm flex items-center gap-2 text-neutral-700 dark:text-neutral-200 hover:bg-neutral-100 dark:hover:bg-neutral-700 transition-colors cursor-pointer"
        >
          <svg
            className="w-3.5 h-3.5 text-neutral-400"
            fill="none"
            viewBox="0 0 24 24"
            stroke="currentColor"
            strokeWidth={2}
          >
            <path strokeLinecap="round" strokeLinejoin="round" d="M13 10V3L4 14h7v7l9-11h-7z" />
          </svg>
          {t('activities.contextMenu.ungroupMultisport')}
        </button>
      )}
      <div className="border-t border-neutral-100 dark:border-neutral-700 my-1" />
      <button
        onClick={() => {
          onDelete([state.activityId], state.activityTitle)
          onClose()
        }}
        className="w-full text-left px-3 py-2 text-sm flex items-center gap-2 text-red-600 dark:text-red-400 hover:bg-red-50 dark:hover:bg-red-950/30 transition-colors cursor-pointer"
      >
        <svg className="w-3.5 h-3.5" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2}>
          <path
            strokeLinecap="round"
            strokeLinejoin="round"
            d="M19 7l-.867 12.142A2 2 0 0116.138 21H7.862a2 2 0 01-1.995-1.858L5 7m5 4v6m4-6v6m1-10V4a1 1 0 00-1-1h-4a1 1 0 00-1 1v3M4 7h16"
          />
        </svg>
        {t('activities.contextMenu.delete')}
      </button>
    </div>
  )
}
