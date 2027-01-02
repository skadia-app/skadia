import { type KeyboardEvent, useCallback, useLayoutEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { SendHorizonal, Square } from 'lucide-react'
import { DictationButton } from '@/components/dictation/DictationButton'
import { useDictation } from '@/components/dictation/dictationContext'
import { Spinner } from '@/components/ui/Spinner'
import { isDictatedInput } from '@/lib/dictation/textField'

/** As much as the API accepts. */
const MAX_LENGTH = 4000

interface ChatInputProps {
  /** Resolves to false when the message was not delivered. */
  onSend: (message: string) => Promise<boolean>
  onCancel?: () => void
  disabled?: boolean
  placeholder?: string
  /** A message that still waits for dictated words is not sent into another conversation. */
  conversation?: string | null
}

export default function ChatInput({ onSend, onCancel, disabled, placeholder, conversation }: ChatInputProps) {
  const { t } = useTranslation()
  const [value, setValue] = useState('')
  const [field, setField] = useState<HTMLTextAreaElement | null>(null)
  const { isDictating, isWaiting, stopWaiting, lastWords } = useLastWords(field, conversation)

  useLayoutEffect(() => {
    if (field) fitHeight(field, value)
  }, [field, value])

  const handleSend = async () => {
    if (!field || disabled || isWaiting) return
    if (isDictating && !(await lastWords())) return
    const text = field.value
    const message = text.trim()
    if (!message) return
    setValue('')
    if (await onSend(message)) return
    // Give the text back, unless something new has been typed by now.
    setValue(current => current || text)
  }

  const handleKeyDown = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === 'Enter' && !e.shiftKey) {
      e.preventDefault()
      void handleSend()
    }
  }

  const sendLabel = t(disabled ? 'chatPage.input.cancel' : 'chatPage.input.send')
  return (
    <div className="border-t border-neutral-200 p-3 dark:border-neutral-800">
      <div className="rounded-xl border border-neutral-200 bg-white transition-colors focus-within:ring-2 focus-within:ring-accent-DEFAULT dark:border-neutral-700 dark:bg-neutral-900">
        <textarea
          ref={setField}
          value={value}
          onChange={e => {
            // Whoever goes on typing is not done yet.
            if (!isDictatedInput()) stopWaiting()
            setValue(e.target.value)
          }}
          onKeyDown={handleKeyDown}
          disabled={disabled}
          maxLength={MAX_LENGTH}
          rows={3}
          placeholder={placeholder ?? t('chatPage.input.placeholder')}
          className="block max-h-[40vh] w-full resize-none rounded-t-xl bg-transparent px-3 pt-2.5 text-sm focus:outline-none disabled:cursor-not-allowed disabled:opacity-50"
        />
        <div className="flex items-center justify-end gap-2 px-2 pt-1.5 pb-2">
          <span className="mr-auto pl-1 text-xs text-neutral-400 tabular-nums">
            {value.length}/{MAX_LENGTH}
          </span>
          <DictationButton field={field} disabled={disabled} />
          <button
            type="button"
            onClick={disabled ? onCancel : () => void handleSend()}
            disabled={disabled ? !onCancel : !value.trim() && !isDictating}
            className="shrink-0 cursor-pointer rounded-lg bg-accent-DEFAULT p-2 text-white transition-colors hover:bg-accent-600 disabled:cursor-not-allowed disabled:opacity-40"
            aria-label={sendLabel}
            title={sendLabel}
          >
            <SendIcon stop={disabled} waiting={isWaiting} />
          </button>
        </div>
      </div>
    </div>
  )
}

function SendIcon({ stop, waiting }: { stop?: boolean; waiting: boolean }) {
  if (stop) return <Square className="h-4 w-4" />
  return waiting ? <Spinner className="h-4 w-4" /> : <SendHorizonal className="h-4 w-4" />
}

/** Sending while dictation runs ends it and waits until its last words are in the field. */
function useLastWords(field: HTMLTextAreaElement | null, conversation?: string | null) {
  const dictation = useDictation()
  const [isWaiting, setIsWaiting] = useState(false)
  /** The message that waits, if any. */
  const waiting = useRef<symbol | null>(null)
  const stopWaiting = useCallback(() => {
    waiting.current = null
    setIsWaiting(false)
  }, [])
  // Also when the page goes away.
  useLayoutEffect(() => stopWaiting, [conversation, stopWaiting])
  const isDictating = field !== null && Boolean(dictation?.dictations.some(other => other.field === field))

  /** False if the message must not be sent: text is missing, or the user went on. */
  const lastWords = async (): Promise<boolean> => {
    if (!dictation || !field) return true
    const message = Symbol()
    waiting.current = message
    setIsWaiting(true)
    const complete = await dictation.complete(field)
    if (waiting.current !== message) return false
    stopWaiting()
    return complete
  }
  return { isDictating, isWaiting, stopWaiting, lastWords }
}

/** Grows with the text. What was at the lower edge stays there, so the newest words remain in view. */
function fitHeight(field: HTMLTextAreaElement, value: string) {
  const { scrollTop } = field
  const atEnd = field.selectionEnd === value.length
  field.style.height = 'auto'
  field.style.height = `${field.scrollHeight}px`
  field.scrollTop = atEnd ? field.scrollHeight : scrollTop
}
