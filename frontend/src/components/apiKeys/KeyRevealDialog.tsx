import { type ReactNode, useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { ModalShell } from '@/components/ui/ModalShell'
import { CopyButton } from './CopyButton'

interface KeyRevealDialogProps {
  title: string
  /** The plain key. The caller holds it only while this dialog is open. */
  secret: string
  copyFailedMessage?: string
  className?: string
  /** How to use the key, below it. */
  children?: ReactNode
  onClose: () => void
}

/** Shows a new key once; closes only after the user confirms having stored it. */
export function KeyRevealDialog({
  title,
  secret,
  copyFailedMessage,
  className,
  children,
  onClose,
}: KeyRevealDialogProps) {
  const { t } = useTranslation()
  const titleId = useId()
  const [acknowledged, setAcknowledged] = useState(false)

  return (
    <ModalShell
      onClose={acknowledged ? onClose : () => {}}
      maxWidth="max-w-xl"
      className={className}
      ariaLabelledBy={titleId}
    >
      <div className="space-y-4">
        <h2 id={titleId} className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
          {title}
        </h2>
        <p className="text-sm text-amber-700 dark:text-amber-300 rounded-lg border border-amber-300 bg-amber-50 px-3 py-2 dark:border-amber-700 dark:bg-amber-950/40">
          {t('account.apiKeys.reveal.oneTimeNotice')}
        </p>

        <div className="flex items-center gap-2 rounded-lg border border-neutral-300 dark:border-neutral-700 bg-neutral-50 dark:bg-neutral-900 p-3">
          <code
            data-testid="revealed-api-key"
            className="flex-1 break-all font-mono text-xs text-neutral-900 dark:text-neutral-100 select-all"
          >
            {secret}
          </code>
          <CopyButton text={secret} failedMessage={copyFailedMessage} describedBy={titleId} />
        </div>

        {children}

        <label className="flex items-start gap-2 text-xs text-neutral-700 dark:text-neutral-300 cursor-pointer">
          <input
            type="checkbox"
            checked={acknowledged}
            onChange={e => setAcknowledged(e.target.checked)}
            className="mt-0.5 accent-accent-DEFAULT"
          />
          <span>{t('account.apiKeys.reveal.acknowledgeLabel')}</span>
        </label>

        <div className="flex justify-end">
          <button
            type="button"
            onClick={onClose}
            disabled={!acknowledged}
            className="cursor-pointer rounded-lg bg-accent-DEFAULT px-4 py-2 text-sm font-medium text-white hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed"
          >
            {t('common.close')}
          </button>
        </div>
      </div>
    </ModalShell>
  )
}
