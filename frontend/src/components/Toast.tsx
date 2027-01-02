import { useEffect } from 'react'
import { useTranslation } from 'react-i18next'
import type { Toast, ToastType } from '@/lib/toast'
import { useToast } from '@/lib/toast'

const DEFAULT_DURATION_MS = 4000

interface ToastItemProps {
  toast: Toast
}

function getToastStyles(type: ToastType) {
  switch (type) {
    case 'success':
      return {
        bg: 'bg-emerald-50 dark:bg-emerald-950',
        border: 'border-emerald-200 dark:border-emerald-800',
        text: 'text-emerald-800 dark:text-emerald-300',
        icon: '✓',
        iconColor: 'text-emerald-600 dark:text-emerald-400',
      }
    case 'error':
      return {
        bg: 'bg-rose-50 dark:bg-rose-950',
        border: 'border-rose-200 dark:border-rose-800',
        text: 'text-rose-800 dark:text-rose-300',
        icon: '✕',
        iconColor: 'text-rose-600 dark:text-rose-400',
      }
    case 'warning':
      return {
        bg: 'bg-amber-50 dark:bg-amber-950',
        border: 'border-amber-200 dark:border-amber-800',
        text: 'text-amber-800 dark:text-amber-300',
        icon: '⚠',
        iconColor: 'text-amber-600 dark:text-amber-400',
      }
    case 'info':
    default:
      return {
        bg: 'bg-blue-50 dark:bg-blue-950',
        border: 'border-blue-200 dark:border-blue-800',
        text: 'text-blue-800 dark:text-blue-300',
        icon: 'ℹ',
        iconColor: 'text-blue-600 dark:text-blue-400',
      }
  }
}

export function ToastItem({ toast }: ToastItemProps) {
  const { t } = useTranslation()
  const { removeToast } = useToast()
  const styles = getToastStyles(toast.type)
  const { id, duration = DEFAULT_DURATION_MS } = toast

  // The timer belongs to the shown toast: it ends when the toast is closed or unmounted.
  useEffect(() => {
    if (duration === 0) return
    const timer = setTimeout(() => removeToast(id), duration)
    return () => clearTimeout(timer)
  }, [id, duration, removeToast])

  return (
    <div
      className={`${styles.bg} ${styles.border} border rounded-lg p-4 flex items-start gap-3 compact:w-full min-w-[min(320px,100%)] max-w-[400px] shadow-lg animate-in slide-in-from-bottom-2 fade-in`}
      role="alert"
    >
      <span className={`${styles.iconColor} text-lg font-bold flex-shrink-0`}>{styles.icon}</span>
      <div className="flex-1 flex items-start gap-3 min-w-0">
        <div className="min-w-0 flex-1">
          <div className={`${styles.text} font-semibold text-sm`}>{toast.title}</div>
          {toast.message && (
            <div className={`${styles.text} text-xs mt-1 max-h-40 overflow-y-auto wrap-break-word opacity-90`}>
              {toast.message}
            </div>
          )}
        </div>
        {toast.action && (
          <button
            type="button"
            onClick={() => {
              toast.action!.onClick()
              removeToast(toast.id)
            }}
            className={`${styles.text} text-xs font-semibold underline underline-offset-2 hover:opacity-70 cursor-pointer whitespace-nowrap flex-shrink-0`}
          >
            {toast.action.label}
          </button>
        )}
      </div>
      <button
        type="button"
        onClick={() => removeToast(toast.id)}
        className={`${styles.iconColor} hover:opacity-70 flex-shrink-0 mt-0.5 cursor-pointer pointer-coarse:-m-3 pointer-coarse:size-11`}
        aria-label={t('common.close')}
      >
        ✕
      </button>
    </div>
  )
}

export function ToastContainer() {
  const { toasts } = useToast()

  return (
    // In front of everything, also of the editors and dialogs that cover the page. On a phone below the
    // header of the page, because buttons such as “Save” are at the bottom.
    <div className="fixed bottom-4 right-4 z-[400] flex max-w-[500px] flex-col items-end gap-3 compact:bottom-auto compact:left-4 compact:top-16 compact:max-w-none compact:pointer-events-none compact:*:pointer-events-auto">
      {toasts.map(toast => (
        <ToastItem key={toast.id} toast={toast} />
      ))}
    </div>
  )
}
