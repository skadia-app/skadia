import { useState } from 'react'
import type { Activity } from '@/api/types'

export function useActivitySelection() {
  const [selectedIds, setSelectedIds] = useState<Set<string>>(new Set())
  const [lastSelectedIdx, setLastSelectedIdx] = useState<number | null>(null)

  function toggleSelect(activities: Activity[], id: string, idx: number, shiftKey: boolean) {
    setSelectedIds(prev => {
      const next = new Set(prev)
      if (shiftKey && lastSelectedIdx !== null) {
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

  function selectAll(activities: Activity[]) {
    setSelectedIds(new Set(activities.map(a => a.id)))
  }

  function clearSelection() {
    setSelectedIds(new Set())
    setLastSelectedIdx(null)
  }

  return { selectedIds, toggleSelect, selectAll, clearSelection }
}
