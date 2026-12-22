/**
 * Undo history for any editor, as pure functions over immutable values.
 *
 * T is the edited value, L the name of a step. Names are keys, not display
 * texts. A function that has nothing to do returns the history it was given.
 */

interface HistoryEntry<T, L> {
  value: T
  /**
   * Identifies the value. Never reused, so an editor can remember the revision
   * it saved and compare, no matter how many steps the history still holds.
   */
  revision: number
  /** The step that led to this value. */
  label: L | null
  mergeKey: string | null
}

export interface EditHistory<T, L> {
  /** Oldest first. */
  past: HistoryEntry<T, L>[]
  present: HistoryEntry<T, L>
  /** The next one to redo first. */
  future: HistoryEntry<T, L>[]
  /** A step with many intermediate values, such as a drag, and the value it started from. */
  open: { before: HistoryEntry<T, L>; label: L } | null
  limit: number
  nextRevision: number
}

/** `make` receives the revision of the value it creates. */
export function createHistory<T, L>(make: (revision: number) => T, limit: number): EditHistory<T, L> {
  return startAt(make, limit, 0)
}

/** Starts over with a new value. Revisions continue, so an old one never matches again. */
export function reset<T, L>(history: EditHistory<T, L>, make: (revision: number) => T): EditHistory<T, L> {
  return startAt(make, history.limit, history.nextRevision)
}

function startAt<T, L>(make: (revision: number) => T, limit: number, revision: number): EditHistory<T, L> {
  return {
    past: [],
    present: { value: make(revision), revision, label: null, mergeKey: null },
    future: [],
    open: null,
    limit,
    nextRevision: revision + 1,
  }
}

/**
 * Adds a step and drops the steps to redo. An open step is completed first.
 * Repeating the merge key of the latest step replaces its value and name
 * instead of adding another step. Use another key to end the run, for example
 * after saving, if undo should be able to return to the value reached so far.
 */
export function commit<T, L>(
  history: EditHistory<T, L>,
  value: T,
  label: L,
  mergeKey: string | null = null,
): EditHistory<T, L> {
  const h = finish(history)
  if (Object.is(value, h.present.value)) return h
  // Undo and redo clear the key they arrive at, so there is nothing to redo here.
  const merges = mergeKey !== null && mergeKey === h.present.mergeKey
  return {
    ...h,
    past: merges ? h.past : withStep(h.past, h.present, h.limit),
    present: { value, revision: h.nextRevision, label, mergeKey },
    future: [],
    nextRevision: h.nextRevision + 1,
  }
}

/** Opens a step for many intermediate values. A step that is already open is completed first. */
export function begin<T, L>(history: EditHistory<T, L>, label: L): EditHistory<T, L> {
  const h = finish(history)
  return { ...h, open: { before: h.present, label } }
}

/** Sets an intermediate value of the open step. Without one, for example after undo during a drag, it does nothing. */
export function change<T, L>(history: EditHistory<T, L>, value: T): EditHistory<T, L> {
  if (!history.open || Object.is(value, history.present.value)) return history
  return {
    ...history,
    present: { value, revision: history.nextRevision, label: history.open.label, mergeKey: null },
    nextRevision: history.nextRevision + 1,
  }
}

/**
 * Turns the open step into a single step, or into none without any `change`.
 * To drop a step that ends where it began, call `cancel` instead.
 */
export function finish<T, L>(history: EditHistory<T, L>): EditHistory<T, L> {
  const { open, present } = history
  if (!open) return history
  if (open.before.revision === present.revision) return { ...history, open: null }
  return { ...history, past: withStep(history.past, open.before, history.limit), future: [], open: null }
}

/** Abandons the open step and restores the value it started from as it was, including its merge key. */
export function cancel<T, L>(history: EditHistory<T, L>): EditHistory<T, L> {
  if (!history.open) return history
  return { ...history, present: history.open.before, open: null }
}

/** Goes back one step. An open step is cancelled instead. */
export function undo<T, L>(history: EditHistory<T, L>): EditHistory<T, L> {
  if (history.open) {
    const h = cancel(history)
    return { ...h, present: withoutMergeKey(h.present) }
  }
  const previous = history.past.at(-1)
  if (!previous) return history
  return {
    ...history,
    past: history.past.slice(0, -1),
    present: withoutMergeKey(previous),
    future: [history.present, ...history.future],
  }
}

/** Repeats the step undone last. Not possible while a step is open. */
export function redo<T, L>(history: EditHistory<T, L>): EditHistory<T, L> {
  if (!canRedo(history)) return history
  const [next, ...future] = history.future
  return { ...history, past: [...history.past, history.present], present: withoutMergeKey(next), future }
}

/**
 * Changes values without adding a step or a revision, for results that arrive
 * in the background. Runs over every value, also those to redo and the one
 * before an open step; `update` returns the values it does not mean unchanged.
 */
export function patch<T, L>(history: EditHistory<T, L>, update: (value: T, revision: number) => T): EditHistory<T, L> {
  let changed = false
  const patchEntry = (entry: HistoryEntry<T, L>): HistoryEntry<T, L> => {
    const value = update(entry.value, entry.revision)
    if (Object.is(value, entry.value)) return entry
    changed = true
    return { ...entry, value }
  }

  const { open } = history
  const present = patchEntry(history.present)
  const patched: EditHistory<T, L> = {
    ...history,
    past: history.past.map(patchEntry),
    present,
    future: history.future.map(patchEntry),
    // Before its first change, an open step starts from the present entry itself.
    open: open && { ...open, before: open.before === history.present ? present : patchEntry(open.before) },
  }
  return changed ? patched : history
}

export function canUndo<T, L>(history: EditHistory<T, L>): boolean {
  return history.open !== null || history.past.length > 0
}

export function canRedo<T, L>(history: EditHistory<T, L>): boolean {
  return history.open === null && history.future.length > 0
}

/** The step that undo would take back. */
export function undoLabel<T, L>(history: EditHistory<T, L>): L | null {
  if (history.open) return history.open.label
  // The oldest value may still carry the name of a step that fell out of the limit.
  return canUndo(history) ? history.present.label : null
}

/** The step that redo would repeat. */
export function redoLabel<T, L>(history: EditHistory<T, L>): L | null {
  return canRedo(history) ? history.future[0].label : null
}

function withStep<T, L>(past: HistoryEntry<T, L>[], entry: HistoryEntry<T, L>, limit: number): HistoryEntry<T, L>[] {
  const next = [...past, entry]
  return next.slice(Math.max(0, next.length - limit))
}

/** Later steps must not merge into a value reached by undo or redo. */
function withoutMergeKey<T, L>(entry: HistoryEntry<T, L>): HistoryEntry<T, L> {
  return entry.mergeKey === null ? entry : { ...entry, mergeKey: null }
}
