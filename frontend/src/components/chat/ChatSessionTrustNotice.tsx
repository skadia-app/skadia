import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Zap } from 'lucide-react'
import type { ChatWriteTrust } from '@/api/chat'

interface ChatSessionTrustNoticeProps {
  state: ChatWriteTrust | null
  onDisable: () => Promise<void>
  // Called when switching the grant off failed.
  onError: () => void
}

// Shows that single changes run without asking in this chat and lets the user
// switch that off again.
export default function ChatSessionTrustNotice({ state, onDisable, onError }: ChatSessionTrustNoticeProps) {
  const { t } = useTranslation()
  const [busy, setBusy] = useState(false)

  if (!state?.session?.auto_confirm_single) return null
  // The grant only gives auto_single, so it needs a cap that allows it.
  if (state.max_level === 'ask') return null

  const paused = state.session.foreign_content

  async function disable() {
    setBusy(true)
    try {
      await onDisable()
    } catch {
      onError()
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="flex min-w-0 items-center gap-2 rounded-lg border border-neutral-200 px-2.5 py-1 text-xs text-neutral-600 dark:border-neutral-700 dark:text-neutral-400">
      <Zap className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
      <span className="min-w-0 truncate">
        {paused ? t('chatPage.session.trust.paused') : t('chatPage.session.trust.active')}
      </span>
      <button
        type="button"
        disabled={busy}
        onClick={() => void disable()}
        className="shrink-0 cursor-pointer font-medium text-accent-DEFAULT hover:underline disabled:cursor-not-allowed disabled:opacity-50"
      >
        {t('chatPage.session.trust.disable')}
      </button>
    </div>
  )
}
