import { useTranslation } from 'react-i18next'
import { useDialogFocus } from '@/hooks/useDialogFocus'
import { cn } from '@/lib/utils'

interface ModalShellProps {
  onClose: () => void
  maxWidth?: string
  children: React.ReactNode
  className?: string
  /** Id of the element that names the dialog, usually its heading. */
  ariaLabelledBy?: string
  /** Accessible name when no visible heading names the dialog. */
  ariaLabel?: string
  /** Id of the element that explains the dialog, e.g. the question of a confirmation. */
  ariaDescribedBy?: string
}

export function ModalShell({
  onClose,
  maxWidth = 'max-w-lg',
  children,
  className,
  ariaLabelledBy,
  ariaLabel,
  ariaDescribedBy,
}: ModalShellProps) {
  const { t } = useTranslation()
  const { panelRef, handleKeyDown, handleFocus } = useDialogFocus(onClose)

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center"
      role="dialog"
      aria-modal="true"
      aria-labelledby={ariaLabelledBy}
      aria-label={ariaLabelledBy ? undefined : (ariaLabel ?? t('common.dialog'))}
      aria-describedby={ariaDescribedBy}
      onFocus={handleFocus}
    >
      <div className="absolute inset-0 bg-black/50 backdrop-blur-sm" onClick={onClose} />
      <div
        ref={panelRef}
        tabIndex={-1}
        onKeyDown={handleKeyDown}
        className={cn(
          // A dialog portalled to the page body inherits no text colour from the layout.
          'relative z-10 rounded-xl border border-neutral-200 dark:border-neutral-800 bg-white dark:bg-neutral-900 text-neutral-900 dark:text-neutral-100 shadow-xl p-6 outline-none',
          maxWidth,
          className,
        )}
      >
        {children}
      </div>
    </div>
  )
}
