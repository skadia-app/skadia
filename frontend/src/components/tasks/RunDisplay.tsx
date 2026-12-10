import { Ban, Check, CircleMinus, RefreshCw, X } from 'lucide-react'
import { getRunStatusLabel, type RunMessage } from '@/lib/taskLabels'

/** Status of a run with its icon. */
export function RunStatusBadge({ status }: { status: string | null | undefined }) {
  const icon =
    status === 'completed' ? (
      <Check size={13} className="text-emerald-600 dark:text-emerald-400" aria-hidden="true" />
    ) : status === 'failed' ? (
      <X size={13} className="text-red-600 dark:text-red-400" aria-hidden="true" />
    ) : status === 'cancelled' ? (
      <Ban size={13} className="text-neutral-500 dark:text-neutral-400" aria-hidden="true" />
    ) : status === 'skipped' ? (
      <CircleMinus size={13} className="text-neutral-500 dark:text-neutral-400" aria-hidden="true" />
    ) : status === 'running' ? (
      <RefreshCw size={13} className="animate-spin text-accent-DEFAULT" aria-hidden="true" />
    ) : null
  return (
    <span className="inline-flex items-center gap-1 font-medium">
      {icon}
      {getRunStatusLabel(status)}
    </span>
  )
}

/** Failure or note of a run in its localized text, with the untranslated technical detail as code. */
export function RunMessageLine({ message, tone }: { message: RunMessage; tone: 'error' | 'note' }) {
  return (
    <div
      className={`mt-0.5 text-xs ${tone === 'error' ? 'text-red-700 dark:text-red-400' : 'text-neutral-600 dark:text-neutral-400'}`}
    >
      {message.text}
      {message.detail && (
        <>
          {' '}
          <code className="break-all font-mono text-neutral-500 dark:text-neutral-500">{message.detail}</code>
        </>
      )}
    </div>
  )
}
