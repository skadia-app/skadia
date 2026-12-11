import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { X } from 'lucide-react'

/** Title row of a dialog with its close button; `titleId` names the dialog (see ModalShell). */
export function ModalHeader({
  titleId,
  onClose,
  children,
}: {
  titleId: string
  onClose: () => void
  children: ReactNode
}) {
  const { t } = useTranslation()
  return (
    <div className="flex items-start justify-between gap-3">
      <h2 id={titleId} className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
        {children}
      </h2>
      <button
        type="button"
        onClick={onClose}
        aria-label={t('common.close')}
        className="rounded p-1 text-neutral-400 hover:text-neutral-700 dark:hover:text-neutral-200 cursor-pointer"
      >
        <X size={16} aria-hidden="true" />
      </button>
    </div>
  )
}
