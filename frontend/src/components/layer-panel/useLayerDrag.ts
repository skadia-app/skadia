import { useCallback, useState } from 'react'
import type { LayerEntry, useLayerOrder } from '@/hooks/useLayerOrder'

interface DragState {
  draggingKey: string | null
  overKey: string | null
}

/** Stands for the empty end of a zone as the place to drop on. */
export const zoneEndKey = (zone: LayerEntry['zone']): string => `__zone-end-${zone}`

export function useLayerDrag(onMoveTo: ReturnType<typeof useLayerOrder>['moveTo']) {
  const [state, setState] = useState<DragState>({ draggingKey: null, overKey: null })

  const onDragStart = useCallback((e: React.DragEvent, key: string) => {
    e.dataTransfer.effectAllowed = 'move'
    e.dataTransfer.setData('text/plain', key)
    setState({ draggingKey: key, overKey: null })
  }, [])

  const onDragOver = useCallback((e: React.DragEvent, key: string) => {
    e.preventDefault()
    e.dataTransfer.dropEffect = 'move'
    setState(s => (s.overKey === key ? s : { ...s, overKey: key }))
  }, [])

  const onDragEnd = useCallback(() => {
    setState({ draggingKey: null, overKey: null })
  }, [])

  const onDrop = useCallback(
    (e: React.DragEvent, targetKey: string) => {
      e.preventDefault()
      const fromKey = e.dataTransfer.getData('text/plain') || state.draggingKey
      if (!fromKey || fromKey === targetKey) {
        setState({ draggingKey: null, overKey: null })
        return
      }
      onMoveTo(fromKey, targetKey)
      setState({ draggingKey: null, overKey: null })
    },
    [onMoveTo, state.draggingKey],
  )

  // Drop on an empty zone area → append to that zone.
  const onDropZone = useCallback(
    (e: React.DragEvent, zone: 'above' | 'below') => {
      e.preventDefault()
      const fromKey = e.dataTransfer.getData('text/plain') || state.draggingKey
      if (!fromKey) {
        setState({ draggingKey: null, overKey: null })
        return
      }
      onMoveTo(fromKey, null, zone)
      setState({ draggingKey: null, overKey: null })
    },
    [onMoveTo, state.draggingKey],
  )

  const onDragOverZone = useCallback((e: React.DragEvent, zone: 'above' | 'below') => {
    e.preventDefault()
    e.dataTransfer.dropEffect = 'move'
    const sentinel = zoneEndKey(zone)
    setState(s => (s.overKey === sentinel ? s : { ...s, overKey: sentinel }))
  }, [])

  return { state, onDragStart, onDragOver, onDragEnd, onDrop, onDragOverZone, onDropZone }
}

export type LayerDragApi = ReturnType<typeof useLayerDrag>

export interface RowDragProps {
  entryKey: string
  isDragging: boolean
  isOver: boolean
  onDragStart: (e: React.DragEvent, key: string) => void
  onDragOver: (e: React.DragEvent, key: string) => void
  onDragEnd: () => void
  onDrop: (e: React.DragEvent, key: string) => void
}

export function rowDragHandlers(p: RowDragProps) {
  return {
    draggable: true,
    onDragStart: (e: React.DragEvent) => p.onDragStart(e, p.entryKey),
    onDragOver: (e: React.DragEvent) => p.onDragOver(e, p.entryKey),
    onDragEnd: p.onDragEnd,
    onDrop: (e: React.DragEvent) => p.onDrop(e, p.entryKey),
  }
}

export function buildRowDrag(entryKey: string, dnd: LayerDragApi): RowDragProps {
  return {
    entryKey,
    isDragging: dnd.state.draggingKey === entryKey,
    isOver: dnd.state.overKey === entryKey && dnd.state.draggingKey !== null && dnd.state.draggingKey !== entryKey,
    onDragStart: dnd.onDragStart,
    onDragOver: dnd.onDragOver,
    onDragEnd: dnd.onDragEnd,
    onDrop: dnd.onDrop,
  }
}
