import { useMemo, useSyncExternalStore } from 'react'
import { ANONYMOUS_USER_ID } from '@/providers/UserProvider'
import { type Combo, comboOf, type ComboProblem, comboProblem, sameKeys } from './combo'
import { type Shortcut, type ShortcutId, SHORTCUTS } from './list'

/** The keys of every shortcut; null means it has none. */
export type Bindings = Record<ShortcutId, Combo | null>
type Choices = Partial<Bindings>

const LIST: Record<ShortcutId, Shortcut> = SHORTCUTS
export const SHORTCUT_IDS = Object.keys(SHORTCUTS) as ShortcutId[]

/** Per account and browser: the keys that are free differ from computer to computer. */
const storageKey = (userId: string) => `skadia-shortcuts:${userId}`
const listeners = new Set<() => void>()

function readStored(userId: string): string | null {
  if (userId === ANONYMOUS_USER_ID) return null
  try {
    return localStorage.getItem(storageKey(userId))
  } catch {
    return null
  }
}

function collide(a: ShortcutId, comboA: Combo, b: ShortcutId, comboB: Combo): boolean {
  return sameKeys(comboA, comboB, Boolean(LIST[a].eitherCommand || LIST[b].eitherCommand))
}

function parseStored(stored: string | null): Record<string, unknown> {
  try {
    const values: unknown = JSON.parse(stored ?? 'null')
    if (typeof values === 'object' && values !== null && !Array.isArray(values)) return { ...values }
  } catch {
    // Not written by Skadia.
  }
  return {}
}

/** What the user changed. Values that are unreadable or no longer allowed count as not set. */
function parseChoices(stored: string | null): Choices {
  const values = parseStored(stored)
  const choices: Choices = {}
  for (const id of SHORTCUT_IDS) {
    const value = values[id]
    if (!LIST[id].changeable) continue
    if (value === null) choices[id] = null
    else if (typeof value === 'string' && !comboProblem(value) && !takenBy(id, value, choices)) choices[id] = value
  }
  return choices
}

function takenBy(id: ShortcutId, combo: Combo, among: Choices): ShortcutId | undefined {
  return SHORTCUT_IDS.find(other => {
    const taken = among[other]
    return other !== id && taken != null && collide(id, combo, other, taken)
  })
}

/** A key the user chose wins over the default of another shortcut, which then has none. */
function bind(choices: Choices): Bindings {
  const bindings = {} as Bindings
  for (const id of SHORTCUT_IDS) {
    const choice = choices[id]
    bindings[id] = choice !== undefined ? choice : takenBy(id, LIST[id].combo, choices) ? null : LIST[id].combo
  }
  return bindings
}

/** Whether the key press means this shortcut, with the keys the account has chosen in this browser. */
export function matchesShortcut(id: ShortcutId, e: KeyboardEvent, userId: string): boolean {
  const combo = comboOf(e, LIST[id].eitherCommand)
  return combo !== null && bind(parseChoices(readStored(userId)))[id] === combo
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener)
  // Another tab has changed something.
  window.addEventListener('storage', listener)
  return () => {
    listeners.delete(listener)
    window.removeEventListener('storage', listener)
  }
}

export function useShortcutBindings(userId: string): { bindings: Bindings; isChanged: (id: ShortcutId) => boolean } {
  const stored = useSyncExternalStore(subscribe, () => readStored(userId))
  return useMemo(() => {
    const choices = parseChoices(stored)
    return { bindings: bind(choices), isChanged: id => choices[id] !== undefined }
  }, [stored])
}

/**
 * Stores the keys, or null for none. `undefined` goes back to the default.
 * False if the browser does not let Skadia store anything.
 */
export function saveShortcut(userId: string, id: ShortcutId, combo: Combo | null | undefined): boolean {
  if (userId === ANONYMOUS_USER_ID) return false
  // Another tab may run a newer version, whose shortcuts this one does not know.
  const choices = parseStored(readStored(userId))
  if (combo === undefined || combo === LIST[id].combo) delete choices[id]
  else choices[id] = combo
  try {
    if (Object.keys(choices).length === 0) localStorage.removeItem(storageKey(userId))
    else localStorage.setItem(storageKey(userId), JSON.stringify(choices))
  } catch {
    return false
  }
  for (const listener of listeners) listener()
  return true
}

export type Refusal = { reason: ComboProblem } | { reason: 'taken'; by: ShortcutId }

/** Why the shortcut cannot get these keys, or null if it can. */
export function refusalOf(id: ShortcutId, combo: Combo, bindings: Bindings): Refusal | null {
  const by = takenBy(id, combo, bindings)
  if (by) return { reason: 'taken', by }
  const problem = comboProblem(combo)
  return problem && { reason: problem }
}
