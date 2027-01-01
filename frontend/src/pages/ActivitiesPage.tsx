import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useQueryClient } from '@tanstack/react-query'
import { useNavigate } from 'react-router-dom'
import type { Activity } from '@/api/types'
import { apiFetch } from '@/lib/auth'
import { invalidateAfterCountingChange } from '@/lib/countingInvalidation'
import { invalidateAfterSportAnswer } from '@/lib/sportConflictInvalidation'
import RecomputeModal from '@/components/RecomputeModal'
import DeleteConfirmModal from '@/components/DeleteConfirmModal'
import SportConflictModal from '@/components/SportConflictModal'
import ActivityQuickEditModal from '@/components/activity/ActivityQuickEditModal'
import { useCurrentUserId } from '@/providers/UserProvider'

import { ActivitySelectionBar } from './activities/ActivitySelectionBar'
import { useActivityDownloads } from './activities/useActivityDownloads'
import { ActivityContextMenu, type ContextMenuState } from './activities/ActivityContextMenu'
import { ActivityListHeader, ActivityListPagination, ActivityListSentinel } from './activities/ActivityListControls'
import { ActivityTable } from './activities/ActivityTable'
import { useActivityExpansions } from './activities/useActivityExpansions'
import { useActivitySelection } from './activities/useActivitySelection'
import { useActivitiesListing } from './activities/useActivitiesListing'
import { GroupModal } from './activities/GroupModal'
import { OpenTabsDialog, type OpenTabsItem } from './activities/OpenTabsDialog'

export default function ActivitiesPage() {
  const currentUserId = useCurrentUserId()
  const userId = currentUserId && currentUserId !== 'anon' ? currentUserId : undefined
  return <ActivitiesList key={userId} userId={userId} />
}

function ActivitiesList({ userId }: { userId: string | undefined }) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  // Context menu state.
  const [contextMenu, setContextMenu] = useState<ContextMenuState | null>(null)

  const selection = useActivitySelection()
  const { selected, selectedIds, clearSelection } = selection

  const listing = useActivitiesListing(clearSelection, userId)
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

  const expansions = useActivityExpansions()

  // Activity action dialogs.
  const [conflictActivity, setConflictActivity] = useState<Activity | null>(null)
  const [quickEditActivity, setQuickEditActivity] = useState<Activity | null>(null)
  const [recentlySavedId, setRecentlySavedId] = useState<string | null>(null)
  const [recomputeIds, setRecomputeIds] = useState<string[] | null>(null)
  const [deleteIds, setDeleteIds] = useState<string[] | null>(null)
  const [deleteTitle, setDeleteTitle] = useState<string | null>(null)
  const [deleteHasChildren, setDeleteHasChildren] = useState(false)
  const [openTabsItems, setOpenTabsItems] = useState<OpenTabsItem[] | null>(null)
  const [groupModalIds, setGroupModalIds] = useState<string[] | null>(null)

  const { zipLoading, handleZipDownload } = useActivityDownloads(activities)

  function openDelete(ids: string[], title?: string | null) {
    setDeleteIds(ids)
    setDeleteTitle(title ?? null)
    setDeleteHasChildren(
      ids.some(id => {
        const activity = activities.find(a => a.id === id) ?? selected.get(id)
        return activity?.sport_type === 'multisport' || !!activity?.fusion_memberships?.length
      }),
    )
  }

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
          onDelete={openDelete}
          onZip={handleZipDownload}
          onOpenTabs={items => setOpenTabsItems(items)}
          onQuickEdit={id => {
            const activity = activities.find(a => a.id === id)
            if (activity) setQuickEditActivity(activity)
          }}
          onGroup={ids => setGroupModalIds(ids)}
          onUngroup={async id => {
            await apiFetch(`/api/v1/activities/${id}/group`, { method: 'DELETE' })
            invalidateAfterCountingChange(queryClient)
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
          onDeleted={clearSelection}
          hasChildren={deleteHasChildren}
        />
      )}
      {openTabsItems && <OpenTabsDialog items={openTabsItems} onClose={() => setOpenTabsItems(null)} />}
      {groupModalIds && (
        <GroupModal
          activityIds={groupModalIds}
          hasFusion={activities.some(a => groupModalIds.includes(a.id) && !!a.fusion_memberships?.length)}
          onClose={() => setGroupModalIds(null)}
          onGrouped={parentId => {
            clearSelection()
            // The selection does not list the sources whose groups were dissolved.
            invalidateAfterCountingChange(queryClient, 'all')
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
            invalidateAfterSportAnswer(queryClient, conflictActivity.id)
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
        selection={selection}
        jumpDate={jumpDate}
        recentlySavedId={recentlySavedId}
        lastActivityId={lastActivityId}
        expansions={expansions}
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
        onDelete={openDelete}
      />

      {!listing.isInfinite && <ActivityListPagination listing={listing} />}
    </div>
  )
}
