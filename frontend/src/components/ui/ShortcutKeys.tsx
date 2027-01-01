import { Fragment } from 'react'
import { useTranslation } from 'react-i18next'
import { type Combo, isMac, type Modifier, splitCombo } from '@/lib/shortcuts/combo'
import { useShortcutBindings } from '@/lib/shortcuts/bindings'
import type { ShortcutId } from '@/lib/shortcuts/list'
import { useCurrentUserId } from '@/providers/UserProvider'

const MAC_ORDER: Modifier[] = ['ctrl', 'alt', 'shift', 'mod']
const MAC_SYMBOLS: Record<Modifier, string> = { ctrl: '⌃', alt: '⌥', shift: '⇧', mod: '⌘', meta: '⌘' }

/** Some letters have no single capital, such as ß. */
function upperCase(key: string): string {
  const upper = key.toUpperCase()
  return upper.length === key.length ? upper : key
}

interface KeyCap {
  name: string
  label: string
}

/** The keys in the order people read them, with the symbols of a Mac there. */
function useKeyCaps(combo: Combo | null): KeyCap[] {
  const { t } = useTranslation()
  if (!combo) return []
  const mac = isMac()
  const { modifiers, key } = splitCombo(combo)
  const ordered = mac ? MAC_ORDER.filter(modifier => modifiers.includes(modifier)) : modifiers
  const keyName = key === 'space' ? t('settings.shortcuts.keys.space') : upperCase(key)
  return [
    ...ordered.map(modifier => {
      const name = t(`settings.shortcuts.keys.${mac ? 'mac' : 'other'}.${modifier}`)
      return { name, label: mac ? MAC_SYMBOLS[modifier] : name }
    }),
    { name: keyName, label: keyName },
  ]
}

/** The keys as plain text for a tooltip, or nothing if the shortcut has none. */
export function useShortcutText(id: ShortcutId): string {
  const { bindings } = useShortcutBindings(useCurrentUserId())
  return useKeyCaps(bindings[id])
    .map(cap => cap.label)
    .join(isMac() ? '' : '+')
}

/** The keys of a shortcut as small key caps. */
export function ShortcutKeys({ combo }: { combo: Combo }) {
  const mac = isMac()
  const caps = useKeyCaps(combo)
  return (
    <span>
      <span className="sr-only">{caps.map(cap => cap.name).join(' + ')}</span>
      <span aria-hidden="true" className="inline-flex flex-wrap items-center gap-1">
        {caps.map((cap, index) => (
          <Fragment key={cap.name}>
            {index > 0 && !mac && <span className="text-xs text-neutral-400 dark:text-neutral-500">+</span>}
            <kbd className="inline-flex min-w-6 items-center justify-center rounded-md border border-b-2 border-neutral-300 bg-neutral-50 px-1.5 py-0.5 font-sans text-xs font-medium text-neutral-700 dark:border-neutral-600 dark:bg-neutral-800 dark:text-neutral-200">
              {cap.label}
            </kbd>
          </Fragment>
        ))}
      </span>
    </span>
  )
}
