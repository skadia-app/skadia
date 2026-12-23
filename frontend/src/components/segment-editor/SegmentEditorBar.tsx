import type { MouseEvent, ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { cn } from '@/lib/utils'

/** What the editor hands to the bar of every mode. */
export interface SegmentEditorBarActions {
  onSave: () => void
  saving: boolean
}

interface SegmentEditorBarProps extends SegmentEditorBarActions {
  /** Above the row of buttons. */
  header?: ReactNode
  /** The buttons of the mode. */
  children: ReactNode
  canSave: boolean
}

/** The bar below the map: the tools of a mode, and saving at the same place in all of them. */
export function SegmentEditorBar({ header, children, canSave, onSave, saving }: SegmentEditorBarProps) {
  const { t } = useTranslation()
  return (
    <div className="border-t border-neutral-200 dark:border-neutral-800 bg-neutral-50 dark:bg-neutral-900 px-3 py-2">
      {header}
      <div className="flex flex-wrap items-center gap-2">
        {children}
        <button
          type="button"
          onClick={onSave}
          disabled={!canSave}
          aria-disabled={saving}
          className={cn(
            'ml-auto h-8 rounded-md px-3 text-xs font-medium text-white transition-colors shadow-sm',
            'bg-accent-DEFAULT hover:bg-accent-600',
            'focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT focus-visible:ring-offset-1',
            'disabled:pointer-events-none disabled:opacity-40 aria-disabled:opacity-40',
          )}
        >
          {t('common.save')}
        </button>
      </div>
    </div>
  )
}

interface BarButtonProps {
  icon?: ReactNode
  label: string
  /** The label this place shows at other times. The button is wide enough for both, so its neighbours stay put. */
  otherLabel?: string
  title?: string
  onClick: (e: MouseEvent) => void
  disabled?: boolean
}

export function BarButton({ icon, label, otherLabel, title = label, onClick, disabled }: BarButtonProps) {
  return (
    <button
      type="button"
      onClick={onClick}
      disabled={disabled}
      title={title}
      className={cn(
        'flex h-8 items-center gap-1.5 rounded-md px-2 text-xs [&>svg]:size-3.5',
        'bg-neutral-100 dark:bg-neutral-800 text-neutral-600 dark:text-neutral-300',
        'border border-neutral-200 dark:border-neutral-700',
        'transition-colors hover:bg-neutral-200 dark:hover:bg-neutral-700 hover:text-neutral-900 dark:hover:text-white',
        'focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT',
        'disabled:pointer-events-none disabled:opacity-40',
      )}
    >
      {icon}
      <span className="grid text-left">
        <span className="col-start-1 row-start-1">{label}</span>
        {otherLabel && (
          <span aria-hidden="true" className="invisible col-start-1 row-start-1">
            {otherLabel}
          </span>
        )}
      </span>
    </button>
  )
}
