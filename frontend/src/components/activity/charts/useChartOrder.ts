import { useRef, useEffect, useCallback, useState } from 'react'

export function useChartOrder(segGroup: string, availableIds: string[], hasStreams: boolean) {
  const storageKey = `skadia-charts-${segGroup}`
  const [chartOrder, setChartOrder] = useState<string[]>(() => {
    try {
      return JSON.parse(localStorage.getItem(`${storageKey}-order`) ?? 'null') ?? []
    } catch {
      return []
    }
  })
  const [hiddenIds, setHiddenIds] = useState<Set<string>>(() => {
    try {
      return new Set(JSON.parse(localStorage.getItem(`${storageKey}-hidden`) ?? '[]'))
    } catch {
      return new Set()
    }
  })

  // Drag state
  const dragIdRef = useRef<string | null>(null)
  const [dropTargetId, setDropTargetId] = useState<string | null>(null)

  const toggleChart = useCallback(
    (id: string) => {
      setHiddenIds(prev => {
        const next = new Set(prev)
        if (next.has(id)) next.delete(id)
        else next.add(id)
        localStorage.setItem(`${storageKey}-hidden`, JSON.stringify([...next]))
        return next
      })
    },
    [storageKey],
  )

  const handleChartDrop = useCallback(
    (targetId: string) => {
      const from = dragIdRef.current
      setDropTargetId(null)
      dragIdRef.current = null
      if (!from || from === targetId) return
      setChartOrder(prev => {
        const next = [...prev]
        const fi = next.indexOf(from)
        const ti = next.indexOf(targetId)
        if (fi === -1 || ti === -1) return prev
        next.splice(fi, 1)
        next.splice(ti, 0, from)
        localStorage.setItem(`${storageKey}-order`, JSON.stringify(next))
        return next
      })
    },
    [storageKey],
  )

  const handleChartDragEnd = useCallback(() => {
    dragIdRef.current = null
    setDropTargetId(null)
  }, [])

  const effectiveOrder = [
    ...chartOrder.filter(id => availableIds.includes(id)),
    ...availableIds.filter(id => !chartOrder.includes(id)),
  ]
  useEffect(() => {
    if (hasStreams && effectiveOrder.join(',') !== chartOrder.join(',')) setChartOrder(effectiveOrder)
  }, [chartOrder, effectiveOrder, hasStreams])

  return {
    effectiveOrder,
    hiddenIds,
    dragIdRef,
    dropTargetId,
    setDropTargetId,
    toggleChart,
    handleChartDrop,
    handleChartDragEnd,
  }
}
