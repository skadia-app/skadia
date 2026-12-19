import { useTranslation } from 'react-i18next'

interface SegmentEditorConfirmationDialogProps {
  id: string
  title: string
  message: string
  confirmLabel: string
  onCancel: () => void
  onConfirm: () => void
}

export function SegmentEditorConfirmationDialog({
  id,
  title,
  message,
  confirmLabel,
  onCancel,
  onConfirm,
}: SegmentEditorConfirmationDialogProps) {
  const { t } = useTranslation()
  return (
    <div
      className="fixed inset-0 z-[300] flex items-center justify-center bg-black/50"
      aria-modal="true"
      role="dialog"
      aria-labelledby={id}
      onClick={e => {
        if (e.target === e.currentTarget) onCancel()
      }}
    >
      <div className="mx-4 w-full max-w-sm rounded-xl border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 p-6 shadow-2xl">
        <h3 id={id} className="text-base font-semibold text-neutral-900 dark:text-neutral-100">
          {title}
        </h3>
        <p className="mt-2 text-sm text-neutral-600 dark:text-neutral-400">{message}</p>
        <div className="mt-5 flex justify-end gap-2">
          <button
            type="button"
            onClick={onCancel}
            className="rounded-md border border-neutral-200 dark:border-neutral-700 bg-neutral-100 dark:bg-neutral-800 px-3 py-1.5 text-sm text-neutral-700 dark:text-neutral-300 transition-colors hover:bg-neutral-200 dark:hover:bg-neutral-700"
          >
            {t('common.cancel')}
          </button>
          <button
            type="button"
            onClick={onConfirm}
            className="rounded-md bg-accent-DEFAULT px-3 py-1.5 text-sm font-medium text-white transition-colors hover:bg-accent-600 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT focus-visible:ring-offset-1"
          >
            {confirmLabel}
          </button>
        </div>
      </div>
    </div>
  )
}
