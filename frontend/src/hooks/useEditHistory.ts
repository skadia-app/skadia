import { useMemo, useRef, useState } from 'react'
import * as editHistory from '@/lib/editHistory'
import type { EditHistory } from '@/lib/editHistory'

/**
 * Holds the undo history of an editor; see `lib/editHistory.ts` for what each
 * function does. The functions stay the same across renders. `make` and `limit`
 * count on the first render only, and `make` must be free of side effects.
 */
export function useEditHistory<T, L>(make: (revision: number) => T, limit: number) {
  const [history, setHistory] = useState(() => editHistory.createHistory<T, L>(make, limit))
  const latest = useRef(history)

  const actions = useMemo(() => {
    // Actions can run back to back before React renders. Apply each transition
    // synchronously so the next action sees it even when React batches the renders.
    const apply = (transition: (h: EditHistory<T, L>) => EditHistory<T, L>) => {
      const previous = latest.current
      const next = transition(previous)
      if (next === previous) return false
      latest.current = next
      setHistory(next)
      return next.present.revision !== previous.present.revision
    }

    return {
      /** The latest value, also before React has rendered it. */
      getValue: () => latest.current.present.value,
      /** The revision that belongs to `getValue()`. */
      getRevision: () => latest.current.present.revision,
      /** Whether a step that `begin` opened is still open, also before React has rendered it. */
      hasOpenStep: () => latest.current.open !== null,
      commit: (value: T, label: L, mergeKey?: string | null) => {
        apply(h => editHistory.commit(h, value, label, mergeKey))
      },
      begin: (label: L) => {
        apply(h => editHistory.begin(h, label))
      },
      change: (value: T) => {
        apply(h => editHistory.change(h, value))
      },
      finish: () => {
        apply(editHistory.finish)
      },
      cancel: () => {
        apply(editHistory.cancel)
      },
      /** Tells whether the editor now shows another value. */
      undo: () => apply(editHistory.undo),
      /** Tells whether the editor now shows another value. */
      redo: () => apply(editHistory.redo),
      patch: (update: (value: T, revision: number) => T) => {
        apply(h => editHistory.patch(h, update))
      },
      reset: (makeNext: (revision: number) => T) => {
        apply(h => editHistory.reset(h, makeNext))
      },
    }
  }, [])

  return {
    ...actions,
    value: history.present.value,
    revision: history.present.revision,
    /** Between `begin` and the end of that step. */
    stepOpen: history.open !== null,
    canUndo: editHistory.canUndo(history),
    canRedo: editHistory.canRedo(history),
    undoLabel: editHistory.undoLabel(history),
    redoLabel: editHistory.redoLabel(history),
  }
}
