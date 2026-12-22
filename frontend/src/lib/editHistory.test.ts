import { describe, expect, it } from 'vitest'
import {
  begin,
  cancel,
  canRedo,
  canUndo,
  change,
  commit,
  createHistory,
  finish,
  patch,
  redo,
  redoLabel,
  reset,
  undo,
  undoLabel,
  type EditHistory,
} from './editHistory'

type History = EditHistory<string, string>

const start = (limit = 20): History => createHistory(() => 'start', limit)

function commitAll(history: History, ...values: string[]): History {
  return values.reduce((h, value) => commit(h, value, `set ${value}`), history)
}

/** Every value in the order undo and redo would reach it. */
const values = (h: History) => [...h.past, h.present, ...h.future].map(entry => entry.value)

describe('steps', () => {
  it('starts without steps and passes the revision of the first value', () => {
    const h = createHistory(revision => ({ savedRevision: revision }), 20)

    expect(h.present.value.savedRevision).toBe(h.present.revision)
    expect(canUndo(h)).toBe(false)
    expect(canRedo(h)).toBe(false)
    expect(undoLabel(h)).toBeNull()
    expect(redoLabel(h)).toBeNull()
  })

  it('walks back and forth and names the next step in each direction', () => {
    const edited = commitAll(start(), 'a', 'b')
    expect(undoLabel(edited)).toBe('set b')

    const undone = undo(edited)
    expect(undone.present.value).toBe('a')
    expect(undoLabel(undone)).toBe('set a')
    expect(redoLabel(undone)).toBe('set b')

    const redone = redo(undone)
    expect(redone.present.value).toBe('b')
    expect(redone.present.revision).toBe(edited.present.revision)
    expect(canRedo(redone)).toBe(false)
  })

  it('drops the steps to redo after a new step', () => {
    const h = commit(undo(commitAll(start(), 'a', 'b')), 'c', 'set c')

    expect(values(h)).toEqual(['start', 'a', 'c'])
    expect(canRedo(h)).toBe(false)
  })

  it('returns the same history when there is nothing to do', () => {
    const undone = undo(commitAll(start(), 'a', 'b'))

    expect(commit(undone, 'a', 'again')).toBe(undone)
    expect(undo(start()).past).toEqual([])
    const fresh = start()
    expect(undo(fresh)).toBe(fresh)
    expect(redo(fresh)).toBe(fresh)
  })

  it('keeps as many steps as the limit and does not mistake the oldest one for the initial value', () => {
    const initial = start(20)
    let h = initial
    for (let i = 1; i <= 21; i++) h = commit(h, `v${i}`, `step ${i}`)

    let steps = 0
    while (canUndo(h)) {
      h = undo(h)
      steps++
    }

    expect(steps).toBe(20)
    expect(h.past).toEqual([])
    expect(h.present.value).toBe('v1')
    expect(h.present.revision).not.toBe(initial.present.revision)
    expect(undoLabel(h)).toBeNull()
  })

  it('keeps no steps with a limit of zero', () => {
    expect(canUndo(commitAll(start(0), 'a', 'b'))).toBe(false)
  })
})

describe('open step', () => {
  const beforeDrag = () => undo(commitAll(start(), 'a', 'b'))
  const dragged = () => {
    let h = begin(beforeDrag(), 'drag')
    for (let i = 0; i < 50; i++) h = change(h, `drag ${i}`)
    return h
  }

  it('leaves past and future alone and offers its own name for undo only', () => {
    const h = dragged()

    expect(h.present.value).toBe('drag 49')
    expect(h.past).toEqual(beforeDrag().past)
    expect(h.future).toEqual(beforeDrag().future)
    expect(undoLabel(h)).toBe('drag')
    expect(canRedo(h)).toBe(false)
    expect(redoLabel(h)).toBeNull()
    expect(redo(h)).toBe(h)
  })

  it('can be undone before the first change and without earlier steps', () => {
    const h = begin(start(), 'drag')

    expect(canUndo(h)).toBe(true)
    expect(undoLabel(h)).toBe('drag')
    expect(undo(h).open).toBeNull()
    expect(undo(h).present.value).toBe('start')
  })

  it('becomes one step', () => {
    const h = finish(dragged())

    expect(values(h)).toEqual(['start', 'a', 'drag 49'])
    expect(undoLabel(h)).toBe('drag')
    expect(undo(h).present.value).toBe('a')
  })

  it('respects the limit', () => {
    const h = finish(change(begin(commitAll(start(2), 'a', 'b'), 'drag'), 'c'))

    expect(values(h)).toEqual(['a', 'b', 'c'])
  })

  it('adds no step and keeps the steps to redo when nothing changed', () => {
    const h = beforeDrag()

    expect(finish(begin(h, 'drag'))).toEqual(h)
    expect(finish(change(begin(h, 'drag'), 'a'))).toEqual(h)
  })

  it.each([
    ['cancel', cancel],
    ['undo', undo],
  ])('%s restores the earlier value together with the steps to redo', (_name, abort) => {
    const h = abort(dragged())

    expect(h.open).toBeNull()
    expect(values(h)).toEqual(['start', 'a', 'b'])
    expect(h.present.value).toBe('a')
    expect(h.present.revision).toBe(beforeDrag().present.revision)
    expect(redo(h).present.value).toBe('b')
  })

  it('is completed by a new step', () => {
    const h = commit(dragged(), 'c', 'set c')

    expect(h.open).toBeNull()
    expect(values(h)).toEqual(['start', 'a', 'drag 49', 'c'])
    expect(undoLabel(undo(h))).toBe('drag')
  })

  it('is completed by a step without a new value', () => {
    const h = commit(dragged(), 'drag 49', 'same')

    expect(h.open).toBeNull()
    expect(values(h)).toEqual(['start', 'a', 'drag 49'])
    expect(undoLabel(h)).toBe('drag')
  })

  it('is completed when another one begins', () => {
    const h = cancel(change(begin(dragged(), 'second'), 'x'))

    expect(values(h)).toEqual(['start', 'a', 'drag 49'])
  })

  it('ignores change, finish and cancel when no step is open', () => {
    const h = commitAll(start(), 'a')

    expect(change(h, 'late')).toBe(h)
    expect(finish(h)).toBe(h)
    expect(cancel(h)).toBe(h)
  })
})

describe('merge key', () => {
  const nudge = (h: History, from: number, to: number) => {
    for (let i = from; i <= to; i++) h = commit(h, `n${i}`, 'nudge', 'point-1')
    return h
  }

  it('merges repeated steps into one with a new revision each time', () => {
    const once = nudge(start(), 1, 1)
    const h = nudge(once, 2, 10)

    expect(values(h)).toEqual(['start', 'n10'])
    expect(h.present.revision).toBeGreaterThan(once.present.revision)
  })

  it('starts a step of its own after undo and after redo', () => {
    const undone = undo(nudge(nudge(start(), 1, 3), 4, 4))
    expect(values(nudge(undone, 5, 6))).toEqual(['start', 'n6'])

    const redone = redo(undone)
    expect(values(nudge(redone, 5, 6))).toEqual(['start', 'n4', 'n6'])

    const back = undo(commit(nudge(start(), 1, 2), 'x', 'set x'))
    expect(values(nudge(back, 3, 4))).toEqual(['start', 'n2', 'n4'])

    const abandoned = undo(begin(nudge(start(), 1, 3), 'drag'))
    expect(values(nudge(abandoned, 4, 5))).toEqual(['start', 'n3', 'n5'])
  })

  it('continues the step after a cancelled one', () => {
    const cancelled = cancel(change(begin(nudge(start(), 1, 3), 'drag'), 'd'))

    expect(values(nudge(cancelled, 4, 5))).toEqual(['start', 'n5'])
  })

  it('takes the name of the latest step', () => {
    const h = commit(nudge(start(), 1, 2), 'x', 'renamed', 'point-1')

    expect(values(h)).toEqual(['start', 'x'])
    expect(undoLabel(h)).toBe('renamed')
  })

  it('does not merge different keys, steps without a key or across an open step', () => {
    expect(values(commit(nudge(start(), 1, 2), 'x', 'nudge', 'point-2'))).toEqual(['start', 'n2', 'x'])
    expect(values(commitAll(start(), 'a', 'b'))).toEqual(['start', 'a', 'b'])
    const interrupted = finish(change(begin(nudge(start(), 1, 2), 'drag'), 'd'))
    expect(values(nudge(interrupted, 3, 4))).toEqual(['start', 'n2', 'd', 'n4'])
  })
})

describe('patch', () => {
  it('reaches every value, including the one before an open step, and keeps revisions and names', () => {
    const h = change(begin(undo(commitAll(start(), 'a', 'b')), 'drag'), 'c')
    const seen: number[] = []

    const patched = patch(h, (value, revision) => {
      seen.push(revision)
      return `${value}!`
    })

    expect(values(patched)).toEqual(['start!', 'c!', 'b!'])
    expect(patched.open?.before.value).toBe('a!')
    expect(new Set(seen).size).toBe(4)
    const revisions = (x: History) => [...x.past, x.present, ...x.future].map(entry => entry.revision)
    expect(revisions(patched)).toEqual(revisions(h))
    expect(undoLabel(patched)).toBe('drag')
    expect(values(cancel(patched))).toEqual(['start!', 'a!', 'b!'])
    expect(redoLabel(cancel(patched))).toBe('set b')
  })

  it('lets the callback choose single values and keeps the others', () => {
    const h = commitAll(start(), 'a', 'b')
    const target = h.past[1].revision

    const patched = patch(h, (value, revision) => (revision === target ? 'fixed' : value))

    expect(values(patched)).toEqual(['start', 'fixed', 'b'])
    expect(patched.present).toBe(h.present)
  })

  it('returns the same history when no value changes', () => {
    const h = begin(commitAll(start(), 'a'), 'drag')

    expect(patch(h, value => value)).toBe(h)
  })

  it('does not turn an untouched open step into a step', () => {
    const h = createHistory<{ n: number }, string>(() => ({ n: 0 }), 20)

    const open = patch(begin(h, 'drag'), ({ n }) => ({ n: n + 1 }))
    expect(open.open?.before).toBe(open.present)
    const patched = finish(open)

    expect(canUndo(patched)).toBe(false)
    expect(patched.present.value).toEqual({ n: 1 })
  })
})

describe('reset', () => {
  it('starts over without reusing a revision', () => {
    const h = change(begin(undo(commitAll(start(3), 'a', 'b')), 'drag'), 'c')

    const fresh = reset(h, revision => `loaded ${revision}`)

    expect(values(fresh)).toEqual([`loaded ${fresh.present.revision}`])
    expect(fresh.present.revision).toBeGreaterThan(h.present.revision)
    expect(fresh.open).toBeNull()
    expect(fresh.limit).toBe(3)
    expect(commit(fresh, 'x', 'set x').present.revision).toBeGreaterThan(fresh.present.revision)
  })

  it('does not reuse the revision of a cancelled value', () => {
    const open = change(begin(start(), 'drag'), 'dropped')

    expect(commit(cancel(open), 'x', 'set x').present.revision).toBeGreaterThan(open.present.revision)
  })
})
