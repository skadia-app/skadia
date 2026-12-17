import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useToast } from '@/lib/toast'
import { useQueryClient } from '@tanstack/react-query'
import { useNavigate } from 'react-router-dom'
import { downloadActivitiesZip } from '@/api/activities'
import { fetchRecordingGroup } from '@/api/recordingGroups'
import type { Activity } from '@/api/types'
import type { ExportFormat } from '@/api/activities'
import { apiDownload } from '@/api/client'
import { apiFetch } from '@/lib/auth'
import { triggerBlobDownload } from '@/lib/utils'
import { displayActivityTitle } from '@/lib/activityTitle'
import RecomputeModal from '@/components/RecomputeModal'
import ValueReviewBulkBar from '@/components/ValueReviewBulkBar'
import DeleteConfirmModal from '@/components/DeleteConfirmModal'
import SportConflictModal from '@/components/SportConflictModal'
import ActivityQuickEditModal from '@/components/activity/ActivityQuickEditModal'

import { ActivityContextMenu, type ContextMenuState } from './activities/ActivityContextMenu'
import { ActivityListHeader, ActivityListPagination, ActivityListSentinel } from './activities/ActivityListControls'
import { ActivityTable, type RecordingGroupRows } from './activities/ActivityTable'
import { useActivitiesListing } from './activities/useActivitiesListing'
import { GroupModal } from './activities/GroupModal'
import { OpenTabsDialog, type OpenTabsItem } from './activities/OpenTabsDialog'
import { ZipDropdown } from './activities/ActivityExportMenus'

export default function ActivitiesPage() {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  // Context menu state.
  const [contextMenu, setContextMenu] = useState<ContextMenuState | null>(null)

  // Multi-select state.
  const [selectedIds, setSelectedIds] = useState<Set<string>>(new Set())
  const [lastSelectedIdx, setLastSelectedIdx] = useState<number | null>(null)

  const listing = useActivitiesListing(clearSelection)
  const {
    activities,
    filters,
    sortBy,
    sortIndicator,
    toggleSort,
    isLoading,
    isFetching,
    jumpDate,
    lastActivityId,
    visitActivity,
  } = listing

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

  // The selection bar offers formats (with the original's own) only for one
  // selected activity; several download as one ZIP of their originals.
  const singleSelected = selectedIds.size === 1 ? activities.find(a => selectedIds.has(a.id)) : undefined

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

      <ActivityListHeader listing={listing} />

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
        onVisitActivity={visitActivity}
        onOpenMenu={setContextMenu}
        onQuickEdit={setQuickEditActivity}
        onConflictClick={setConflictActivity}
      />

      {listing.isInfinite && <ActivityListSentinel listing={listing} />}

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

      {!listing.isInfinite && <ActivityListPagination listing={listing} />}
    </div>
  )
}
