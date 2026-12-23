import { useCallback, useEffect, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import type { UndoControls } from '@/components/shared/UndoRedoButtons'
import { useUndoShortcuts } from '@/hooks/useUndoShortcuts'
import type { PlannerStep, useRoutePlanner } from '@/hooks/useRoutePlanner'
import { useToast } from '@/lib/toast'

const UNDO_TOASTS = 'route-planner-undo'

interface PlannerUndoOptions {
  planner: ReturnType<typeof useRoutePlanner>
  /** The drag of a point on the map, see `useRouteEditor`. */
  drag: { isDragging: boolean; cancelDrag: () => boolean }
  enabled: boolean
}

/** Undo and redo on the map page: buttons, keys, and a message after steps that replace the whole route. */
export function usePlannerUndo({
  planner,
  drag: { isDragging, cancelDrag },
  enabled,
}: PlannerUndoOptions): UndoControls {
  const { t } = useTranslation()
  const { undo, redo, cancelStep, revision, undoStep, redoStep } = planner

  // During a drag, undo only ends the drag, and redo does nothing. The history stays as it was.
  const onUndo = useCallback(() => {
    if (cancelDrag()) cancelStep()
    else undo()
  }, [cancelDrag, cancelStep, undo])
  const onRedo = useCallback(() => {
    if (!isDragging) redo()
  }, [isDragging, redo])

  useUndoShortcuts({ undo: onUndo, redo: onRedo, enabled })
  useReplacedRouteMessage({ revision, undoStep, hasRoute: planner.waypoints.length > 0, onUndo })

  const text = (action: 'undo' | 'redo', step: PlannerStep | null) =>
    step && !isDragging
      ? t(`routePlanner.history.${action}Step`, { step: t(`routePlanner.history.steps.${step}`) })
      : t(`routePlanner.history.${action}`)
  return {
    onUndo,
    onRedo,
    canUndo: planner.canUndo || isDragging,
    canRedo: planner.canRedo && !isDragging,
    undoText: text('undo', undoStep),
    redoText: text('redo', redoStep),
  }
}

interface ReplacedRouteMessageOptions {
  revision: number
  undoStep: PlannerStep | null
  hasRoute: boolean
  onUndo: () => void
}

/** Offers undo right after the route was cleared or replaced, until the next change. */
function useReplacedRouteMessage({ revision, undoStep, hasRoute, onUndo }: ReplacedRouteMessageOptions) {
  const { t } = useTranslation()
  const { addToast, clearGroup } = useToast()
  const seen = useRef({ latest: revision, hadRoute: hasRoute })

  useEffect(() => {
    // Undo and redo lead to revisions that have been there before.
    const isNew = revision > seen.current.latest
    const { hadRoute } = seen.current
    seen.current = { latest: Math.max(revision, seen.current.latest), hadRoute: hasRoute }
    if (!isNew || !hadRoute || (undoStep !== 'clear' && undoStep !== 'applySuggestion')) return
    addToast({
      type: 'info',
      title: t(`routePlanner.history.steps.${undoStep}`),
      duration: 8000,
      group: UNDO_TOASTS,
      action: { label: t('routePlanner.history.undo'), onClick: onUndo },
    })
    return () => clearGroup(UNDO_TOASTS)
  }, [revision, undoStep, hasRoute, onUndo, addToast, clearGroup, t])
}
