import { useState } from 'react'
import { fetchRecordingGroup } from '@/api/recordingGroups'
import type { Activity, RecordingGroupMember } from '@/api/types'
import { apiFetch } from '@/lib/auth'

interface RecordingGroupRows {
  members: RecordingGroupMember[]
  primaryActivityId: string | null
  error?: boolean
}

export function useActivityExpansions() {
  // Expanded multisport disciplines.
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

  return { expandedIds, childrenMap, toggleExpand, expandedGroupIds, groupMembersMap, toggleGroupExpand }
}
