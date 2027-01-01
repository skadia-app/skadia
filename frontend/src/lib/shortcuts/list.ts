import type { Combo } from './combo'

export interface Shortcut {
  /** Heading it stands under on the settings page. */
  group: 'input' | 'editing'
  combo: Combo
  changeable: boolean
  /** Takes Ctrl and Cmd on every system, as people expect from undo. */
  eitherCommand?: boolean
}

/**
 * All keyboard shortcuts of Skadia. Names and descriptions are in the language
 * files under `settings.shortcuts.items`.
 */
export const SHORTCUTS = {
  dictation: { group: 'input', combo: 'mod+shift+d', changeable: true },
  undo: { group: 'editing', combo: 'mod+z', changeable: false, eitherCommand: true },
  redo: { group: 'editing', combo: 'mod+shift+z', changeable: false, eitherCommand: true },
} satisfies Record<string, Shortcut>

export type ShortcutId = keyof typeof SHORTCUTS
