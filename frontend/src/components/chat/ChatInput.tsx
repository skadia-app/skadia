import { type KeyboardEvent, useLayoutEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { SendHorizonal, Square } from 'lucide-react'

/** As much as the API accepts. */
const MAX_LENGTH = 4000

interface ChatInputProps {
  /** Resolves to false when the message was not delivered. */
  onSend: (message: string) => Promise<boolean>
  onCancel?: () => void
  disabled?: boolean
  placeholder?: string
}

export default function ChatInput({ onSend, onCancel, disabled, placeholder }: ChatInputProps) {
  const { t } = useTranslation()
  const [value, setValue] = useState('')
  const [field, setField] = useState<HTMLTextAreaElement | null>(null)

  useLayoutEffect(() => {
    if (field) fitHeight(field, value)
  }, [field, value])

  const handleSend = async () => {
    const message = value.trim()
    if (!message || disabled) return
    setValue('')
    if (await onSend(message)) return
    // Give the text back, unless something new has been typed by now.
    setValue(current => current || value)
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
          onChange={e => setValue(e.target.value)}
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
          <button
            type="button"
            onClick={disabled ? onCancel : () => void handleSend()}
            disabled={disabled ? !onCancel : !value.trim()}
            className="shrink-0 cursor-pointer rounded-lg bg-accent-DEFAULT p-2 text-white transition-colors hover:bg-accent-600 disabled:cursor-not-allowed disabled:opacity-40"
            aria-label={sendLabel}
            title={sendLabel}
          >
            {disabled ? <Square className="h-4 w-4" /> : <SendHorizonal className="h-4 w-4" />}
          </button>
        </div>
      </div>
    </div>
  )
}

/** Grows with the text. What was at the lower edge stays there, so the newest words remain in view. */
function fitHeight(field: HTMLTextAreaElement, value: string) {
  const { scrollTop } = field
  const atEnd = field.selectionEnd === value.length
  field.style.height = 'auto'
  field.style.height = `${field.scrollHeight}px`
  field.scrollTop = atEnd ? field.scrollHeight : scrollTop
}
