import { useEffect, useEffectEvent, useId, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useDictation } from '@/components/dictation/dictationContext'
import { SettingsSection } from '@/components/ui/SettingsSection'
import { ShortcutKeys } from '@/components/ui/ShortcutKeys'
import {
  type Bindings,
  type Refusal,
  refusalOf,
  saveShortcut,
  SHORTCUT_IDS,
  useShortcutBindings,
} from '@/lib/shortcuts/bindings'
import { type Combo, comboOf, isMac, isModifierKey } from '@/lib/shortcuts/combo'
import { type Shortcut, type ShortcutId, SHORTCUTS } from '@/lib/shortcuts/list'
import { useToast } from '@/lib/toast'
import { useCurrentUserId } from '@/providers/UserProvider'

const PREFIX = 'settings.shortcuts'
const LIST: Record<ShortcutId, Shortcut> = SHORTCUTS
const GROUPS = [...new Set(SHORTCUT_IDS.map(id => LIST[id].group))]
const LINK = 'cursor-pointer rounded text-sm text-accent-DEFAULT hover:underline'

/** All keyboard shortcuts, and the keys of those that can be changed. */
export function ShortcutsSection() {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const userId = useCurrentUserId()
  const { bindings, isChanged } = useShortcutBindings(userId)

  const save = (id: ShortcutId, combo: Combo | null | undefined) => {
    if (!saveShortcut(userId, id, combo)) addToast({ type: 'error', title: t(`${PREFIX}.saveFailed`), duration: 0 })
  }

  return (
    <SettingsSection title={t(`${PREFIX}.title`)} description={t(`${PREFIX}.description`)}>
      {GROUPS.map(group => (
        <section key={group} aria-labelledby={`shortcuts-${group}`}>
          <h3
            id={`shortcuts-${group}`}
            className="text-xs font-semibold uppercase tracking-wide text-neutral-500 dark:text-neutral-400"
          >
            {t(`${PREFIX}.groups.${group}`)}
          </h3>
          <ul className="divide-y divide-neutral-100 dark:divide-neutral-800/60">
            {SHORTCUT_IDS.filter(id => LIST[id].group === group).map(id => (
              <ShortcutRow
                key={id}
                id={id}
                bindings={bindings}
                changed={isChanged(id)}
                onSave={combo => save(id, combo)}
              />
            ))}
          </ul>
        </section>
      ))}
    </SettingsSection>
  )
}

interface ShortcutRowProps {
  id: ShortcutId
  bindings: Bindings
  changed: boolean
  onSave: (combo: Combo | null | undefined) => void
}

function ShortcutRow({ id, bindings, changed, onSave }: ShortcutRowProps) {
  const { t } = useTranslation()
  const nameId = useId()
  const changeButton = useRef<HTMLButtonElement>(null)
  const [recording, setRecording] = useState(false)
  const [refusal, setRefusal] = useState<Refusal | { reason: PressProblem } | null>(null)
  const combo = bindings[id]
  const dictation = useDictation()
  const isOff = id === 'dictation' && (dictation?.availability ?? 'hidden') === 'hidden'

  const stop = () => {
    setRecording(false)
    setRefusal(null)
  }
  const start = () => {
    setRecording(true)
    // Some browsers do not focus a button that was clicked, and losing the focus ends the recording.
    changeButton.current?.focus()
  }
  const record = (pressed: Combo) => {
    const problem = refusalOf(id, pressed, bindings)
    setRefusal(problem)
    if (problem) return
    setRecording(false)
    onSave(pressed)
  }
  useKeyRecorder(recording, { onCombo: record, onProblem: reason => setRefusal({ reason }), onCancel: stop })

  // The button that was pressed goes away with its action, so the focus moves to one that stays.
  const switchOff = () => {
    changeButton.current?.focus()
    onSave(null)
  }
  const reset = () => {
    const problem = refusalOf(id, LIST[id].combo, bindings)
    setRefusal(problem)
    if (problem) return
    changeButton.current?.focus()
    onSave(undefined)
  }

  return (
    <li className="flex flex-col gap-2 py-3 sm:flex-row sm:items-start sm:justify-between sm:gap-6">
      <div className="min-w-0">
        <p id={nameId} className="text-sm font-medium text-neutral-900 dark:text-neutral-100">
          {t(`${PREFIX}.items.${id}.name`)}
        </p>
        <p className="mt-0.5 text-xs text-neutral-500 dark:text-neutral-400">
          {t(`${PREFIX}.items.${id}.description`)}
        </p>
        {isOff && (
          <p className="mt-0.5 text-xs text-neutral-500 italic dark:text-neutral-400">{t(`${PREFIX}.dictationOff`)}</p>
        )}
      </div>
      <div className="flex shrink-0 flex-col gap-1.5 sm:max-w-xs sm:items-end">
        <div aria-live="polite">
          {recording ? (
            <span className="rounded-md border border-dashed border-accent-DEFAULT px-2 py-0.5 text-xs text-neutral-700 dark:text-neutral-300">
              {t(`${PREFIX}.press`)}
            </span>
          ) : combo ? (
            <ShortcutKeys combo={combo} />
          ) : (
            <span className="text-sm text-neutral-500 dark:text-neutral-400">{t(`${PREFIX}.none`)}</span>
          )}
        </div>
        {LIST[id].changeable && (
          <div className="flex flex-wrap gap-x-3 gap-y-1">
            <button
              ref={changeButton}
              type="button"
              className={LINK}
              aria-describedby={nameId}
              onClick={recording ? stop : start}
              onBlur={stop}
              // Some browsers take the focus from a button that is pressed, which would end the recording first.
              onMouseDown={recording ? e => e.preventDefault() : undefined}
            >
              {recording ? t('common.cancel') : t(`${PREFIX}.change`)}
            </button>
            {!recording && combo && (
              <button type="button" className={LINK} aria-describedby={nameId} onClick={switchOff}>
                {t(`${PREFIX}.switchOff`)}
              </button>
            )}
            {!recording && changed && (
              <button type="button" className={LINK} aria-describedby={nameId} onClick={reset}>
                {t(`${PREFIX}.reset`)}
              </button>
            )}
          </div>
        )}
        <p role="status" className={refusal ? 'text-xs text-red-600 sm:text-right dark:text-red-400' : 'sr-only'}>
          {refusal && <RefusalText refusal={refusal} />}
        </p>
      </div>
    </li>
  )
}

function RefusalText({ refusal }: { refusal: Refusal | { reason: PressProblem } }) {
  const { t } = useTranslation()
  const name = refusal.reason === 'taken' ? t(`${PREFIX}.items.${refusal.by}.name`) : ''
  const reason = refusal.reason === 'needsModifier' && isMac() ? 'needsModifierOnMac' : refusal.reason
  return <>{t(`${PREFIX}.refused.${reason}`, { name })}</>
}

type PressProblem = 'onlyModifiers' | 'typesCharacter'

interface KeyRecorder {
  onCombo: (combo: Combo) => void
  onProblem: (reason: PressProblem) => void
  onCancel: () => void
}

/** Without a command key, Tab, Esc and the keys that press the focused button keep their meaning. */
function isPlain(e: KeyboardEvent, key: string): boolean {
  return e.key === key && !(e.ctrlKey || e.metaKey || e.altKey)
}

/** Takes the next key presses for itself, before any shortcut or dialog sees them. */
function useKeyRecorder(active: boolean, { onCombo, onProblem, onCancel }: KeyRecorder) {
  const onlyModifiers = useRef(false)

  const onKeyDown = useEffectEvent((e: KeyboardEvent) => {
    // The way out for people who use only the keyboard.
    if (isPlain(e, 'Tab')) return
    e.preventDefault()
    e.stopImmediatePropagation()
    if (e.repeat) return
    onlyModifiers.current = isModifierKey(e.key)
    if (onlyModifiers.current) return
    const combo = comboOf(e)
    if (['Escape', 'Enter', ' '].some(key => isPlain(e, key))) onCancel()
    else if (combo) onCombo(combo)
    else onProblem('typesCharacter')
  })
  const onKeyUp = useEffectEvent((e: KeyboardEvent) => {
    // Otherwise the space bar would press the focused button.
    e.preventDefault()
    e.stopImmediatePropagation()
    if (onlyModifiers.current && isModifierKey(e.key)) onProblem('onlyModifiers')
    onlyModifiers.current = false
  })

  useEffect(() => {
    if (!active) return
    const down = (e: KeyboardEvent) => onKeyDown(e)
    const up = (e: KeyboardEvent) => onKeyUp(e)
    window.addEventListener('keydown', down, true)
    window.addEventListener('keyup', up, true)
    return () => {
      window.removeEventListener('keydown', down, true)
      window.removeEventListener('keyup', up, true)
    }
  }, [active])
}
