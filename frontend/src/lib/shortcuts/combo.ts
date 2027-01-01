/**
 * A key combination as text, e.g. `mod+shift+d`. `mod` is Ctrl, or Cmd on a Mac.
 * The last part is the character the key types on the current layout, or the
 * lower-case name of a key such as `f2` or `space`.
 */
export type Combo = string

const MODIFIERS = ['mod', 'ctrl', 'meta', 'alt', 'shift'] as const
export type Modifier = (typeof MODIFIERS)[number]

const MODIFIER_KEYS = new Set(['Control', 'Meta', 'Alt', 'Shift', 'AltGraph', 'CapsLock', 'Fn', 'Hyper', 'Super'])
const KEYS_WITHOUT_CHARACTER = new Set(['Dead', 'Process', 'Unidentified'])

/** Also true on an iPad, whose keyboards have Cmd as well. */
export function isMac(): boolean {
  return /^(Mac|iP)/.test(navigator.platform)
}

export function isModifierKey(key: string): boolean {
  return MODIFIER_KEYS.has(key)
}

/** Keys that type something of their own or nothing at all, such as AltGr and Option on a Mac. */
function typesCharacter(e: KeyboardEvent): boolean {
  if (KEYS_WITHOUT_CHARACTER.has(e.key) || e.isComposing || e.getModifierState('AltGraph')) return true
  return isMac() && e.altKey && e.key.length === 1
}

function modifiersOf(e: KeyboardEvent, eitherCommand: boolean): Modifier[] {
  const mac = isMac()
  const held: Record<Modifier, boolean> = {
    mod: eitherCommand ? e.ctrlKey || e.metaKey : mac ? e.metaKey : e.ctrlKey,
    ctrl: !eitherCommand && mac && e.ctrlKey,
    meta: !eitherCommand && !mac && e.metaKey,
    alt: e.altKey,
    shift: e.shiftKey,
  }
  return MODIFIERS.filter(modifier => held[modifier])
}

/**
 * The combination of a key press, or null if it is none. With `eitherCommand`,
 * Ctrl and Cmd both count as `mod` on every system.
 */
export function comboOf(e: KeyboardEvent, eitherCommand = false): Combo | null {
  // Autofill can send a keydown event without a key.
  if (!e.key || isModifierKey(e.key) || typesCharacter(e)) return null
  const key = e.key === ' ' ? 'space' : e.key.toLowerCase()
  return [...modifiersOf(e, eitherCommand), key].join('+')
}

export function splitCombo(combo: Combo): { modifiers: Modifier[]; key: string } {
  const modifiers: Modifier[] = []
  let key = combo
  for (;;) {
    const next = MODIFIERS.find(modifier => key.startsWith(`${modifier}+`) && key.length > modifier.length + 1)
    if (!next) return { modifiers, key }
    modifiers.push(next)
    key = key.slice(next.length + 1)
  }
}

/** Whether one key press can mean both, if either side takes Ctrl and Cmd alike. */
export function sameKeys(a: Combo, b: Combo, eitherCommand: boolean): boolean {
  if (!eitherCommand) return a === b
  const plain = (combo: Combo) => combo.replace(/^(mod\+)?(ctrl|meta)\+/, 'mod+')
  return plain(a) === plain(b)
}

const FUNCTION_KEY = /^f([1-9]|1\d|2[0-4])$/

// Combinations the browser or the system keeps for itself, or that nobody could do without.
// Bold, italic and underline belong to text fields that can format.
const RESERVED = new Set([
  ...['n', 't', 'w', 'q', 'r', 'l', 'f', 'p', 's', 'c', 'v', 'x', 'a', 'z', 'y', 'b', 'i', 'u'].map(
    key => `mod+${key}`,
  ),
  // Bookmark, search field, next match, history, downloads and open file.
  ...['d', 'e', 'g', 'h', 'j', 'o'].map(key => `mod+${key}`),
  ...['n', 't', 'w', 'q', 'r', 'v', 'p', 'z', '+', '=', '_'].map(key => `mod+shift+${key}`),
  ...['+', '-', '=', ',', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9'].map(key => `mod+${key}`),
  ...['1', '2', '3', '4', '5', '6', '7', '8', '9'].map(key => `alt+${key}`),
  ...['f5', 'mod+f5', 'shift+f5', 'f6', 'f10', 'f11', 'f12', 'mod+f4', 'alt+f4', 'shift+f10', 'alt+space'],
])
const RESERVED_ON_MAC = new Set([
  'mod+m',
  'mod+space',
  'mod+`',
  'mod+ctrl+f',
  'mod+ctrl+q',
  'mod+[',
  'mod+]',
  'mod+shift+{',
  'mod+shift+}',
])

export type ComboProblem = 'needsModifier' | 'reserved'

/** Why a combination cannot be used as a shortcut, whoever asks for it. */
export function comboProblem(combo: Combo): ComboProblem | null {
  const { modifiers, key } = splitCombo(combo)
  const functionKey = FUNCTION_KEY.test(key)
  if (!functionKey && modifiers.every(modifier => modifier === 'shift')) return 'needsModifier'
  // The Windows key belongs to the system. Enter, Tab, arrows and the like edit text and move around.
  const character = [...key].length === 1 || key === 'space'
  if (modifiers.includes('meta') || !(character || functionKey)) return 'reserved'
  return RESERVED.has(combo) || (isMac() && RESERVED_ON_MAC.has(combo)) ? 'reserved' : null
}
