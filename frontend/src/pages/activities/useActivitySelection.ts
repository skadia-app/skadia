import { useMemo, useState } from 'react'
import type { Activity } from '@/api/types'

export function useActivitySelection() {
  // The rows as they were when selected. A reload in the background can move
  // them off the page, but the selection still covers them.
  const [selected, setSelected] = useState<ReadonlyMap<string, Activity>>(new Map())
  const [lastSelectedIdx, setLastSelectedIdx] = useState<number | null>(null)
  const selectedIds = useMemo(() => new Set(selected.keys()), [selected])

  function toggleSelect(activities: Activity[], id: string, idx: number, shiftKey: boolean) {
    setSelected(prev => {
      const next = new Map(prev)
      if (shiftKey && lastSelectedIdx !== null) {
        const from = Math.min(lastSelectedIdx, idx)
        const to = Math.max(lastSelectedIdx, idx)
        activities.slice(from, to + 1).forEach(a => next.set(a.id, a))
      } else if (!next.delete(id)) {
        next.set(id, activities[idx])
      }
      return next
    })
    setLastSelectedIdx(idx)
  }

  function selectAll(activities: Activity[]) {
    setSelected(new Map(activities.map(a => [a.id, a])))
  }

  function clearSelection() {
    setSelected(new Map())
    setLastSelectedIdx(null)
  }

  return { selected, selectedIds, toggleSelect, selectAll, clearSelection }
}
