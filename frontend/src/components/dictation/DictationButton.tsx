import { useLayoutEffect } from 'react'
import { useTranslation } from 'react-i18next'
import { Mic } from 'lucide-react'
import { useShortcutText } from '@/components/ui/ShortcutKeys'
import { focusForDictation } from '@/lib/dictation/textField'
import { DictationCapsule } from './DictationCapsule'
import { type DictationContextValue, useDictation } from './dictationContext'

interface DictationButtonProps {
  field: HTMLElement | null
  disabled?: boolean
}

/** The microphone of a field. While it records, the capsule takes its place. */
export function DictationButton({ field, disabled }: DictationButtonProps) {
  const dictation = useDictation()
  const claim = dictation?.claim
  useLayoutEffect(() => (field ? claim?.(field) : undefined), [field, claim])

  const current = dictation?.dictations.filter(other => other.field === field).at(-1)
  if (dictation && current) return <DictationCapsule dictation={current} onStop={() => dictation.stop(current)} />
  if (!dictation || dictation.availability === 'hidden') return null
  return <StartButton dictation={dictation} field={field} disabled={disabled} />
}

function StartButton({ dictation, field, disabled }: DictationButtonProps & { dictation: DictationContextValue }) {
  const { t } = useTranslation()
  const keys = useShortcutText('dictation')
  const { availability } = dictation
  const ready = availability === 'ready'
  const label = ready ? t('dictation.start') : t(`dictation.unavailable.${availability}`)
  return (
    <button
      type="button"
      disabled={disabled || !field}
      // Stays in reach of the keyboard, and the press explains what is missing.
      aria-disabled={!ready}
      aria-label={label}
      title={ready && keys ? `${label} (${keys})` : label}
      onMouseDown={e => e.preventDefault()}
      onClick={() => {
        if (!field) return
        if (ready) focusForDictation(field)
        dictation.start(field)
      }}
      className="flex size-8 cursor-pointer items-center justify-center rounded-full text-neutral-500 transition-colors hover:bg-neutral-100 hover:text-neutral-900 focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT disabled:cursor-not-allowed disabled:opacity-50 aria-disabled:opacity-50 dark:text-neutral-400 dark:hover:bg-neutral-800 dark:hover:text-neutral-100"
    >
      <Mic className="size-4" aria-hidden="true" />
    </button>
  )
}
