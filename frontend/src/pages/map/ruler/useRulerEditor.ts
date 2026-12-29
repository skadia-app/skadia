import { useEffect, useRef, useState } from 'react'
import { useEditHistory } from '@/hooks/useEditHistory'
import { hasOwnUndo, useUndoShortcuts } from '@/hooks/useUndoShortcuts'
import { ANONYMOUS_USER_ID } from '@/providers/UserProvider'
import { emptyMeasurement, placePoint, removePoint, toggleRing } from './editing'
import { samePoint, validateLine } from './geometry'
import { readMeasurement, useMeasurementRevision, writeMeasurement } from './storage'
import type { Measurement, Placement, Point, Problem, Selection, WayProfile } from './types'

type Snapshot = Measurement & { series: symbol }
const snapshot = (value: Measurement) => ({ ...value, series: Symbol() })

type Tool = 'closed' | 'result' | Placement
type Edit = 'place' | 'remove' | 'clear' | 'ring' | 'mode' | 'profile'
const append = { kind: 'append' } as const
const resume = (v: Measurement) => (v.points.length < 2 ? append : 'result')

export function useRulerEditor(userId: string, blocked: boolean) {
  const known = userId !== ANONYMOUS_USER_ID
  const generation = useMeasurementRevision()
  const [loadedGeneration, setLoadedGeneration] = useState(generation)
  const history = useEditHistory<Snapshot, Edit>(
    () => snapshot((known && readMeasurement(userId)) || emptyMeasurement()),
    50,
  )
  const { value, getValue } = history
  const [tool, setTool] = useState<Tool>('closed')
  const [selection, setSelection] = useState<Selection | null>(null)
  const [problem, setProblem] = useState<Problem | null>(null)
  const rejectedTarget = useRef<Point | null>(null)
  const [volatile, setVolatile] = useState(false)
  const cancelGesture = useRef<(() => boolean) | null>(null)
  const drag = useRef<number | null>(null)
  const active = tool !== 'closed'
  const placement = typeof tool === 'object' ? tool : null
  const correcting = !!placement && placement.kind !== 'append'

  function transition(next: Tool, selected: Selection | null = null) {
    drag.current = null
    rejectedTarget.current = null
    setProblem(null)
    setSelection(selected)
    setTool(next)
  }
  // Storage invalidation concerns only the ruler. Keep an unrelated draft and map mounted.
  if (generation !== loadedGeneration) {
    setLoadedGeneration(generation)
    history.reset(() => snapshot(emptyMeasurement()))
    transition('closed')
    setVolatile(false)
  }
  function persist(next: Measurement) {
    setVolatile(!known || !writeMeasurement(userId, next))
  }
  function targetChanged(point: Point | null) {
    // Removing a preview after a drop or menu action is not a new target.
    if (point && rejectedTarget.current && !samePoint(rejectedTarget.current, point)) {
      rejectedTarget.current = null
      setProblem(null)
    }
  }
  function change(next: Measurement, edit: Edit, startNew = false, target: Point | null = null) {
    const issue = validateLine(next.points, next.closed)
    if (issue) {
      rejectedTarget.current = target
      setProblem(issue)
      return false
    }
    cancelGesture.current?.()
    history.commit(startNew ? snapshot(next) : { ...next, series: getValue().series }, edit)
    persist(next)
    return true
  }
  function fromMenu(point: Point, replace: boolean) {
    const base = replace ? emptyMeasurement() : getValue()
    const { next } = placePoint({ ...base, closed: false }, append, point)
    if (change(next, 'place', replace, point)) transition(append)
    else setTool(resume(base))
  }
  function place(point: Point, action = placement) {
    if (!action) return
    const before = getValue()
    if (action.kind !== 'append' && !before.points[action.index]) return
    const { next, index } = placePoint(before, action, point)
    if (action.kind === 'move' && samePoint(before.points[index], point)) {
      transition('result', { kind: 'point', index })
      return
    }
    if (!change(next, 'place', false, point)) return
    if (action.kind === 'append') transition(append)
    else transition('result', { kind: 'point', index })
  }
  function remove(index: number) {
    const next = removePoint(getValue(), index)
    if (change(next, 'remove', !next.points.length)) transition(resume(next))
  }
  function ring() {
    const next = toggleRing(getValue())
    if (change(next, 'ring')) transition('result')
  }
  function clear() {
    if (getValue().points.length && change(emptyMeasurement(), 'clear', true)) transition(active ? append : 'closed')
  }
  function restoreEdit(step: () => boolean) {
    if (!step()) return
    const next = getValue()
    persist(next)
    transition(!next.closed && placement?.kind === 'append' ? append : resume(next))
  }
  function travel(redo: boolean) {
    if (document.querySelector('[aria-modal="true"]')) return
    // A held point owns the first history command even before the drag threshold.
    if (cancelGesture.current?.()) return
    if (correcting) {
      if (!redo) transition(resume(getValue()))
      return
    }
    restoreEdit(redo ? history.redo : history.undo)
  }
  const undo = () => travel(false)
  const redo = () => travel(true)
  useUndoShortcuts({ enabled: active && !blocked, undo, redo })
  useEffect(() => {
    if (!active || blocked) return
    function onEscape(e: KeyboardEvent) {
      if (
        e.key !== 'Escape' ||
        hasOwnUndo(e.target) ||
        e.defaultPrevented ||
        e.repeat ||
        document.querySelector('[aria-modal="true"]')
      )
        return
      e.preventDefault()
      // Disarm a pending click even when Escape resumes placement.
      cancelGesture.current?.()
      if (correcting) transition('result', selection)
      else if (selection || (placement && value.points.length >= 2)) transition(resume(value))
      else transition('closed')
    }
    document.addEventListener('keydown', onEscape)
    return () => document.removeEventListener('keydown', onEscape)
  })
  function dragStart(index: number) {
    if (!getValue().points[index]) return
    transition({ kind: 'move', index }, { kind: 'point', index })
    drag.current = index
  }
  function dragEnd(point: Point | null) {
    const index = drag.current
    if (index === null) return
    transition('result', { kind: 'point', index })
    if (point) place(point, { kind: 'move', index })
  }

  return {
    active,
    placement,
    correcting,
    selection,
    value,
    problem,
    targetChanged,
    volatile,
    fromMenu,
    place,
    remove,
    ring,
    clear,
    undo,
    redo,
    cancelGesture,
    dragStart,
    dragEnd,
    canUndo: history.canUndo || correcting,
    canRedo: history.canRedo && !correcting,
    open: () => transition(resume(value)),
    close: () => transition('closed'),
    finish: () => transition(resume(value)),
    resume: () => transition(append),
    select: (s: Selection) => transition('result', s),
    correct: (s: Selection) => transition({ kind: s.kind === 'point' ? 'move' : 'insert', index: s.index }, s),
    cancel: () => transition('result', selection),
    air: () => change({ ...getValue(), mode: 'air' }, 'mode'),
    ways: (profile: WayProfile) => change({ ...getValue(), mode: 'ways', profile }, 'profile'),
    elevation: (enabled: boolean) => {
      // A display preference follows edits, but must not cross a reset or replacement.
      const { series } = getValue()
      history.patch(m => (m.series === series ? { ...m, elevation: enabled } : m))
      persist(getValue())
    },
  }
}
export type RulerEditor = ReturnType<typeof useRulerEditor>
