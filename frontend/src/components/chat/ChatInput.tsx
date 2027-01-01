import { useState, useRef, useLayoutEffect, KeyboardEvent } from 'react'
import { useTranslation } from 'react-i18next'
import { SendHorizonal, Square } from 'lucide-react'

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
  const textareaRef = useRef<HTMLTextAreaElement>(null)

  // Follows the value, so that cleared and restored text resize the field too.
  useLayoutEffect(() => {
    const el = textareaRef.current
    if (!el) return
    el.style.height = 'auto'
    if (value) el.style.height = Math.min(el.scrollHeight, 120) + 'px'
  }, [value])

  const handleSend = async () => {
    const trimmed = value.trim()
    if (!trimmed || disabled) return
    setValue('')
    if (await onSend(trimmed)) return
    // Give the text back, unless something new has been typed by now.
    setValue(current => current || value)
  }

  const handleKeyDown = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === 'Enter' && !e.shiftKey) {
      e.preventDefault()
      handleSend()
    }
  }

  return (
    <div className="flex gap-2 items-end p-3 border-t border-neutral-200 dark:border-neutral-800">
      <div className="flex-1 relative">
        <textarea
          ref={textareaRef}
          value={value}
          onChange={e => setValue(e.target.value)}
          onKeyDown={handleKeyDown}
          disabled={disabled}
          maxLength={2000}
          rows={1}
          placeholder={placeholder ?? t('chatPage.input.placeholder')}
          className="w-full resize-none rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 px-3 py-2 text-sm focus:outline-none focus:ring-2 focus:ring-accent-DEFAULT disabled:opacity-50 disabled:cursor-not-allowed transition-colors"
          style={{ minHeight: '38px', maxHeight: '120px' }}
        />
        <span className="absolute bottom-1 right-2 text-xs text-neutral-400">{value.length}/2000</span>
      </div>
      <button
        onClick={disabled ? onCancel : handleSend}
        disabled={disabled ? !onCancel : !value.trim()}
        className="cursor-pointer p-2 rounded-lg bg-accent-DEFAULT text-white hover:bg-accent-600 disabled:opacity-40 disabled:cursor-not-allowed transition-colors flex-shrink-0"
        title={disabled ? t('chatPage.input.cancel') : t('chatPage.input.send')}
      >
        {disabled ? <Square className="w-4 h-4" /> : <SendHorizonal className="w-4 h-4" />}
      </button>
    </div>
  )
}
