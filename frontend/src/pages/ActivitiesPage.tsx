import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useQueryClient } from '@tanstack/react-query'
import { useNavigate } from 'react-router-dom'
import { fetchRecordingGroup } from '@/api/recordingGroups'
import type { Activity } from '@/api/types'
import { apiFetch } from '@/lib/auth'
import RecomputeModal from '@/components/RecomputeModal'
import DeleteConfirmModal from '@/components/DeleteConfirmModal'
import SportConflictModal from '@/components/SportConflictModal'
import ActivityQuickEditModal from '@/components/activity/ActivityQuickEditModal'

import { ActivitySelectionBar } from './activities/ActivitySelectionBar'
import { useActivityDownloads } from './activities/useActivityDownloads'
import { ActivityContextMenu, type ContextMenuState } from './activities/ActivityContextMenu'
import { ActivityListHeader, ActivityListPagination, ActivityListSentinel } from './activities/ActivityListControls'
import { ActivityTable, type RecordingGroupRows } from './activities/ActivityTable'
import { useActivitiesListing } from './activities/useActivitiesListing'
import { GroupModal } from './activities/GroupModal'
import { OpenTabsDialog, type OpenTabsItem } from './activities/OpenTabsDialog'

export default function ActivitiesPage() {
  const { t } = useTranslation()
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

  const { zipLoading, handleZipDownload } = useActivityDownloads(activities)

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

      <ActivitySelectionBar
        activities={activities}
        selectedIds={selectedIds}
        valueReviewOpen={filters.valueReviewOpen}
        clearSelection={clearSelection}
        zipLoading={zipLoading}
        onDownload={handleZipDownload}
        onOpenTabs={setOpenTabsItems}
        onGroup={setGroupModalIds}
        onRecompute={setRecomputeIds}
        onDelete={setDeleteIds}
      />

      {!listing.isInfinite && <ActivityListPagination listing={listing} />}
    </div>
  )
}
