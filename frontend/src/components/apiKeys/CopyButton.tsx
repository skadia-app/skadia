import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Check, Copy } from 'lucide-react'
import { useToast } from '@/lib/toast'

interface CopyButtonProps {
  text: string
  copiedLabel?: string
  failedMessage?: string
  /** Id of the element that names what is copied. */
  describedBy?: string
}

/** Copies a text and says so on the button. */
export function CopyButton({ text, copiedLabel, failedMessage, describedBy }: CopyButtonProps) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const [copied, setCopied] = useState(false)

  // Several texts can be copied one after another; the button must not keep claiming that its text is the copied one.
  useEffect(() => {
    if (!copied) return
    const timer = setTimeout(() => setCopied(false), 3000)
    return () => clearTimeout(timer)
  }, [copied])

  async function handleCopy() {
    try {
      await navigator.clipboard.writeText(text)
      setCopied(true)
    } catch {
      addToast({ type: 'error', title: failedMessage ?? t('account.apiKeys.reveal.copyFailed'), duration: 0 })
    }
  }

  return (
    <button
      type="button"
      onClick={() => {
        void handleCopy()
      }}
      aria-describedby={describedBy}
      className="inline-flex shrink-0 items-center gap-1.5 rounded-lg border border-neutral-300 dark:border-neutral-600 px-3 py-1.5 text-xs font-medium text-neutral-700 dark:text-neutral-200 hover:bg-neutral-100 dark:hover:bg-neutral-800 cursor-pointer"
    >
      {copied ? (
        <Check className="h-3.5 w-3.5 text-green-600" aria-hidden="true" />
      ) : (
        <Copy className="h-3.5 w-3.5" aria-hidden="true" />
      )}
      {copied ? (copiedLabel ?? t('account.apiKeys.reveal.copied')) : t('account.apiKeys.reveal.copy')}
    </button>
  )
}
