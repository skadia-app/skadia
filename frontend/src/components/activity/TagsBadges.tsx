import { useState, useRef, useEffect, type CSSProperties } from 'react'
import { useTranslation } from 'react-i18next'

const COMMUTE_RADIUS_M = 200
import { haversineM } from '@/lib/geoUtils'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { setActivityDetail } from '@/lib/activityDetailCache'
import { invalidateAfterTagAssignment } from '@/lib/tagInvalidation'
import { useClickOutside } from '@/hooks/useClickOutside'
import { type Tag, fetchTags, createTag, unassignActivitiesFromTag, assignActivitiesToTag } from '@/api/tags'
import { updateActivity } from '@/api/activities'
import {
  getTagBadgeStyle,
  isSystemModifierTag,
  resolveTagByIdOrName,
  resolveTagByName,
  selectableTags,
} from '@/lib/tagUtils'
import { displayTagName } from '@/lib/i18nDisplay'
import type { GroupTag } from '@/api/types'
import CommuteModal from './CommuteModal'
import GroupTagBadges from './GroupTagBadges'

interface CommuteContext {
  hasGps: boolean
  distanceM: number
  startLat: number
  startLon: number
  endLat: number
  endLon: number
}

interface TagsBadgesProps {
  tags: string[]
  groupTags?: GroupTag[]
  activityId: string
  isVirtual?: boolean
  commuteContext?: CommuteContext
}

export default function TagsBadges(props: TagsBadgesProps) {
  const { data: allTags } = useQuery({
    queryKey: ['tags'],
    queryFn: fetchTags,
    staleTime: 60_000, // 1 min — avoids redundant refetches while staying on the page
  })
  return <RecordingTags key={props.activityId} {...props} allTags={allTags} />
}

function RecordingTags({
  allTags,
  tags,
  groupTags,
  activityId,
  isVirtual,
  commuteContext,
}: TagsBadgesProps & { allTags?: Tag[] }) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const [addOpen, setAddOpen] = useState(false)
  const [search, setSearch] = useState('')
  const [showCommuteModal, setShowCommuteModal] = useState(false)
  const [commuteRoundTrip, setCommuteRoundTrip] = useState(false)
  const popoverRef = useRef<HTMLDivElement>(null)
  const searchRef = useRef<HTMLInputElement>(null)

  const fallbackColors = ['#F97316', '#3B82F6', '#22C55E', '#A855F7', '#F43F5E', '#06B6D4']

  function getTagStyle(tagName: string, index: number): CSSProperties {
    const tagObj = resolveTagByName(allTags, tagName)
    if (tagObj?.color) return getTagBadgeStyle(tagObj.color)
    return getTagBadgeStyle(fallbackColors[index % fallbackColors.length])
  }

  // The change may be saved, but the answer with the current activity is missing.
  const refreshAfterError = () => invalidateAfterTagAssignment(queryClient)

  const removeMut = useMutation({
    mutationFn: async ({ name: tagToRemove, tagId }: { name: string; tagId?: string }) => {
      // Read fresh data from cache to avoid stale closure over allTags.
      // Tags with id === '' are "orphan" tags (in activities.tags TEXT[] but not in tags table).
      const currentTags = queryClient.getQueryData<typeof allTags>(['tags']) ?? []
      const resolvedId = tagId || resolveTagByName(currentTags, tagToRemove)?.id
      if (resolvedId) {
        // Proper removal: delete from activity_tags junction table + sync TEXT[] cache.
        await unassignActivitiesFromTag(resolvedId, [activityId])
        // Return fresh activity data for cache update.
        return updateActivity(activityId, {})
      } else {
        // Orphan tag (not in tags table): remove only this exact entry from TEXT[] cache.
        return updateActivity(activityId, { tags: tags.filter(t => t !== tagToRemove) })
      }
    },
    onSuccess: updated => {
      setActivityDetail(queryClient, activityId, updated)
      invalidateAfterTagAssignment(queryClient, activityId)
    },
    onError: refreshAfterError,
  })

  const addMut = useMutation({
    mutationFn: async ({ name: tagToAdd, tagId }: { name: string; tagId?: string }) => {
      // Read fresh data from cache to avoid stale closure over allTags.
      const currentTags = queryClient.getQueryData<typeof allTags>(['tags']) ?? []
      const resolvedId = tagId || resolveTagByName(currentTags, tagToAdd)?.id
      if (resolvedId) {
        // Existing tag → use proper API (clears removal records)
        await assignActivitiesToTag(resolvedId, [activityId])
        return updateActivity(activityId, {})
      }
      if (tags.includes(tagToAdd)) {
        return updateActivity(activityId, {})
      }
      // Orphan tag or edge case → direct TEXT[] update
      return updateActivity(activityId, { tags: [...tags, tagToAdd] })
    },
    onSuccess: (updated, { name: tagName, tagId }) => {
      setActivityDetail(queryClient, activityId, updated)
      invalidateAfterTagAssignment(queryClient, activityId)
      setSearch('')
      setAddOpen(false)

      // Show commute modal when commute system tag is added to GPS activity with sufficient distance
      const currentTags = queryClient.getQueryData<typeof allTags>(['tags']) ?? allTags ?? []
      const tagObj = resolveTagByIdOrName(currentTags, tagId, tagName)
      const isCommuteTag = isSystemModifierTag(tagObj) && tagObj?.system_code === 'is_commute'
      if (isCommuteTag && commuteContext && commuteContext.distanceM >= 400) {
        const startEndDist = haversineM(
          commuteContext.startLat,
          commuteContext.startLon,
          commuteContext.endLat,
          commuteContext.endLon,
        )
        if (startEndDist > COMMUTE_RADIUS_M) {
          setShowCommuteModal(true)
          setCommuteRoundTrip(false)
        } else {
          // Round-trip: offer dwell-based rule with destination zone picker
          setShowCommuteModal(true)
          setCommuteRoundTrip(true)
        }
      }
    },
    onError: refreshAfterError,
  })

  const createAndAddMut = useMutation({
    mutationFn: async (name: string) => {
      const tag = await createTag({ name })
      await assignActivitiesToTag(tag.id, [activityId])
      return updateActivity(activityId, {})
    },
    onSuccess: updated => {
      setActivityDetail(queryClient, activityId, updated)
      invalidateAfterTagAssignment(queryClient, activityId)
      setSearch('')
      setAddOpen(false)
    },
    onError: refreshAfterError,
  })

  // Close popover on click outside
  useClickOutside(
    popoverRef,
    () => {
      setAddOpen(false)
      setSearch('')
    },
    addOpen,
  )

  // Focus search on open
  useEffect(() => {
    if (addOpen) searchRef.current?.focus()
  }, [addOpen])

  const selectable = selectableTags(allTags)
  const assignedIds = new Set(
    tags.flatMap(tagName => {
      const resolved = resolveTagByName(selectable, tagName)
      return resolved?.id ? [resolved.id] : []
    }),
  )
  const assignedExactNames = new Set(tags)
  const searchLower = search.toLowerCase()
  const filtered = selectable
    .filter(tag => !assignedIds.has(tag.id) && !assignedExactNames.has(tag.name))
    .filter(
      tag =>
        !search ||
        tag.name.toLowerCase().includes(searchLower) ||
        displayTagName(tag, t).toLowerCase().includes(searchLower),
    )
    .sort((a, b) => b.activity_count - a.activity_count)

  const searchTrimmed = search.trim()
  const searchTrimmedLower = searchTrimmed.toLowerCase()
  const exactMatch = selectable.some(
    tag => tag.name.toLowerCase() === searchTrimmedLower || displayTagName(tag, t).toLowerCase() === searchTrimmedLower,
  )
  const showCreate = searchTrimmed.length > 0 && !exactMatch

  return (
    <>
      <div className="flex flex-wrap items-center gap-2">
        {/* Add tag button — left of first tag */}
        <div className="relative inline-flex" ref={popoverRef}>
          <button
            onClick={() => setAddOpen(!addOpen)}
            className="inline-flex h-7 w-7 items-center justify-center rounded-full bg-neutral-100 text-xs font-medium text-neutral-500 transition-colors hover:bg-neutral-200 dark:bg-neutral-800 dark:text-neutral-400 dark:hover:bg-neutral-700"
            title={t('tagsBadges.add')}
          >
            +
          </button>

          {addOpen && (
            <div className="absolute left-0 top-full z-50 mt-1 w-56 rounded-lg border border-neutral-200 bg-white shadow-lg dark:border-neutral-700 dark:bg-neutral-900">
              <div className="p-2">
                <input
                  ref={searchRef}
                  value={search}
                  onChange={e => setSearch(e.target.value)}
                  placeholder={t('tagsBadges.searchPlaceholder')}
                  className="w-full rounded border border-neutral-200 bg-transparent px-2 py-1.5 text-sm text-neutral-900 outline-none focus:border-accent-400 dark:border-neutral-700 dark:text-neutral-100"
                />
              </div>
              <div className="max-h-48 overflow-y-auto">
                {filtered.map(tag => (
                  <button
                    key={tag.id}
                    onClick={() => addMut.mutate({ name: tag.name, tagId: tag.id })}
                    className="flex w-full items-center justify-between px-3 py-1.5 text-left text-sm text-neutral-700 hover:bg-neutral-100 dark:text-neutral-300 dark:hover:bg-neutral-800"
                  >
                    <span>{displayTagName(tag, t)}</span>
                    <span className="text-xs text-neutral-400">{tag.activity_count}</span>
                  </button>
                ))}
                {showCreate && (
                  <button
                    onClick={() => createAndAddMut.mutate(searchTrimmed)}
                    className="w-full px-3 py-1.5 text-left text-sm text-accent-600 hover:bg-neutral-100 dark:text-orange-400 dark:hover:bg-neutral-800"
                  >
                    {t('tagsBadges.create', { tag: searchTrimmed })}
                  </button>
                )}
                {filtered.length === 0 && !showCreate && (
                  <div className="px-3 py-2 text-sm text-neutral-400">{t('tagsBadges.empty')}</div>
                )}
              </div>
            </div>
          )}
        </div>

        {tags.map((tag, i) => {
          const tagObj = resolveTagByName(allTags, tag)
          const isHardcoded = Boolean(isVirtual) && isSystemModifierTag(tagObj) && tagObj?.system_code === 'is_virtual'
          const tagLabel = tagObj ? displayTagName(tagObj, t) : tag
          return (
            <span
              key={`${tag}-${i}`}
              className="group inline-flex items-center rounded-full px-2.5 py-1 text-xs font-medium"
              style={getTagStyle(tag, i)}
            >
              {tagLabel}
              {!isHardcoded && (
                <button
                  onClick={() => removeMut.mutate({ name: tag, tagId: tagObj?.id })}
                  aria-label={t('tagsBadges.remove', { tag: tagLabel })}
                  className="ml-1.5 text-xs opacity-0 transition-opacity group-hover:opacity-100 focus-visible:opacity-100 pointer-coarse:-my-2 pointer-coarse:-mr-2.5 pointer-coarse:px-2.5 pointer-coarse:py-2 pointer-coarse:opacity-100"
                  title={t('tagsBadges.remove', { tag: tagLabel })}
                >
                  &times;
                </button>
              )}
            </span>
          )
        })}
        <GroupTagBadges groupTags={groupTags} allTags={allTags} linked />
      </div>

      {showCommuteModal && (
        <CommuteModal
          activityId={activityId}
          isRoundTrip={commuteRoundTrip}
          onClose={() => setShowCommuteModal(false)}
        />
      )}
    </>
  )
}
