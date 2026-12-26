import { useRef, useState } from 'react'
import { fetchChildActivities } from '@/api/activities'
import { fetchRecordingGroup } from '@/api/recordingGroups'
import type { Activity, RecordingGroupMember } from '@/api/types'

interface RecordingGroupRows {
  members: RecordingGroupMember[]
  primaryActivityId: string | null
  error?: boolean
}

export function useActivityExpansions() {
  // Expanded multisport disciplines.
  const [expandedIds, setExpandedIds] = useState<Set<string>>(new Set())
  const [childrenMap, setChildrenMap] = useState<Record<string, Activity[]>>({})
  const [childrenErrors, setChildrenErrors] = useState<Record<string, boolean>>({})
  const pendingChildren = useRef(new Set<string>())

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
    if (!expandedIds.has(id) && !childrenMap[id] && !pendingChildren.current.has(id)) {
      pendingChildren.current.add(id)
      setChildrenErrors(prev => ({ ...prev, [id]: false }))
      try {
        const children = await fetchChildActivities(id)
        setChildrenMap(prev => ({ ...prev, [id]: children }))
      } catch {
        setChildrenErrors(prev => ({ ...prev, [id]: true }))
      } finally {
        pendingChildren.current.delete(id)
      }
    }
  }

  // Expanded recording groups.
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

  return {
    expandedIds,
    childrenMap,
    childrenErrors,
    toggleExpand,
    expandedGroupIds,
    groupMembersMap,
    toggleGroupExpand,
  }
}
