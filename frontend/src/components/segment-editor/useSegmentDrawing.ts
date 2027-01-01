import { useCallback, useMemo, useRef, useState } from 'react'
import { useEditHistory } from '@/hooks/useEditHistory'
import {
  appendPoint,
  appendStroke,
  aroundPoint,
  connectPoints,
  insertPoint,
  isFull,
  movePoint,
  removePoint,
  reverseLine,
  type DrawnLine,
  type DrawTool,
  type FixedEnds,
  type Position,
} from './drawnLine'

/** Names of the steps, translated under `segmentEditor.draw.steps`. */
export type DrawStep = 'add' | 'stroke' | 'insert' | 'move' | 'delete' | 'reverse' | 'clear'

/** Steps that can be undone. */
const HISTORY_LIMIT = 1000

/**
 * The line someone draws: its points, their undo history, the selected point,
 * and whether clicks currently continue the line. The map only shows it, see
 * `useSegmentDrawingMap`.
 */
export function useSegmentDrawing(fixed?: FixedEnds) {
  const history = useEditHistory<DrawnLine, DrawStep>(() => [], HISTORY_LIMIT)
  const { value: line, revision, getValue, getRevision, commit, begin, change, undo } = history
  const [initialRevision] = useState(revision)
  const [finished, setFinished] = useState(false)
  // Without a point there is nothing to edit, however the line became empty.
  const drawing = !finished || line.length === 0
  const [selectedId, setSelectedId] = useState<number | null>(null)
  const lastId = useRef(0)
  const [tool, setTool] = useState<DrawTool>('points')
  // The value of the line whose last stroke did not fit.
  const [shortenedRevision, setShortenedRevision] = useState<number | null>(null)

  // Undo can remove the selected point. While drawing, the last one takes its place.
  const selected = line.find(p => p.id === selectedId) ?? (drawing ? line.at(-1) : undefined) ?? null

  const addPoint = useCallback(
    (at: Position) => {
      if (isFull(getValue())) return
      const id = ++lastId.current
      commit(appendPoint(getValue(), id, at), 'add')
      setFinished(false)
      setSelectedId(id)
    },
    [commit, getValue],
  )

  /** Continues the line with the points of a freehand stroke. */
  const addStroke = useCallback(
    (positions: readonly Position[]) => {
      const next = appendStroke(getValue(), positions, () => ++lastId.current)
      if (next === getValue()) return
      const shortened = next.length - getValue().length < positions.length
      commit(next, 'stroke')
      setFinished(false)
      setSelectedId(lastId.current)
      setShortenedRevision(shortened ? getRevision() : null)
    },
    [commit, getRevision, getValue],
  )
  const forgetShortened = useCallback(() => setShortenedRevision(null), [])

  const undoStep = useCallback(() => {
    forgetShortened()
    return undo()
  }, [forgetShortened, undo])

  const insertPointAt = useCallback(
    (index: number, at: Position) => {
      if (isFull(getValue())) return
      const id = ++lastId.current
      commit(insertPoint(getValue(), index, id, at), 'insert')
      setSelectedId(id)
    },
    [commit, getValue],
  )

  const startMove = useCallback(
    (id: number) => {
      begin('move')
      setSelectedId(id)
    },
    [begin],
  )
  const moveTo = useCallback((id: number, at: Position) => change(movePoint(getValue(), id, at)), [change, getValue])

  /** Moves a point by keyboard. Repeated moves of one point are a single step. */
  const nudgePoint = useCallback(
    (id: number, at: Position) => commit(movePoint(getValue(), id, at), 'move', `nudge-${id}`),
    [commit, getValue],
  )

  const deletePoint = useCallback((id: number) => commit(removePoint(getValue(), id), 'delete'), [commit, getValue])

  const reverse = useCallback(() => commit(reverseLine(getValue()), 'reverse'), [commit, getValue])

  const clear = useCallback(() => {
    if (getValue().length > 0) commit([], 'clear')
  }, [commit, getValue])

  /** Ends drawing. Tells whether there was a line to end. */
  const finishDrawing = () => {
    if (!drawing || line.length === 0) return false
    setFinished(true)
    setSelectedId(selected?.id ?? null)
    return true
  }

  const continueDrawing = useCallback(() => {
    setFinished(false)
    setSelectedId(null)
  }, [])

  /** Tells whether a point was selected. */
  const deselect = () => {
    if (!selected || drawing) return false
    setSelectedId(null)
    return true
  }

  const path = useMemo(() => connectPoints(line, fixed), [line, fixed])
  const movingId = history.stepOpen ? selectedId : null
  const moving = useMemo(() => (movingId === null ? null : aroundPoint(path, movingId, fixed)), [movingId, path, fixed])

  return {
    line,
    path,
    fixed,
    reset: () => {
      history.reset(() => [])
      setFinished(false)
      setSelectedId(null)
    },
    drawing,
    selected,
    full: isFull(line),
    tool,
    setTool,
    /** The last stroke was cut off because the line is full. */
    shortened: revision === shortenedRevision,
    forgetShortened,
    changed: revision !== initialRevision,
    addPoint,
    addStroke,
    insertPoint: insertPointAt,
    selectPoint: setSelectedId,
    /** The point being dragged. It is where it was until the drag ends. */
    moving,
    isMoving: history.hasOpenStep,
    startMove,
    moveTo,
    finishMove: history.finish,
    cancelMove: history.cancel,
    nudgePoint,
    deletePoint,
    reverse,
    clear,
    finishDrawing,
    continueDrawing,
    deselect,
    undo: undoStep,
    redo: history.redo,
    canUndo: history.canUndo,
    canRedo: history.canRedo,
    undoLabel: history.undoLabel,
    redoLabel: history.redoLabel,
  }
}

export type SegmentDrawing = ReturnType<typeof useSegmentDrawing>
