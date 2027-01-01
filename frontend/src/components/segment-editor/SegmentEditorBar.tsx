import type { MouseEvent, ReactNode, RefObject } from 'react'
import { SlidersHorizontal } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { cn } from '@/lib/utils'

/** What the editor hands to the bar of every mode. */
export interface SegmentEditorBarActions {
  onSave: () => void
  saving: boolean
  /** Opens the details on a phone, where they cover the map. */
  details: { name: string; open: boolean; onToggle: () => void; buttonRef: RefObject<HTMLButtonElement | null> }
}

interface SegmentEditorBarProps extends SegmentEditorBarActions {
  /** Above the row of buttons. */
  header?: ReactNode
  /** The buttons of the mode. */
  children: ReactNode
  canSave: boolean
}

/** The bar below the map: the tools of a mode, and saving at the same place in all of them. */
export function SegmentEditorBar({ header, children, canSave, onSave, saving, details }: SegmentEditorBarProps) {
  const { t } = useTranslation()
  return (
    <div
      className={cn(
        'border-t border-neutral-200 dark:border-neutral-800 bg-neutral-50 dark:bg-neutral-900',
        'roomy:flex roomy:flex-wrap roomy:items-center roomy:gap-2 roomy:px-3 roomy:py-2',
        'compact:col-start-1 compact:row-start-2 compact:flex compact:min-h-0 compact:flex-col',
        'low:col-start-2 low:row-start-1 low:border-l low:border-t-0',
      )}
    >
      {/* On a phone the tools scroll if they need more room, and the open details cover them. */}
      <div
        className="roomy:contents compact:min-h-0 compact:overflow-y-auto compact:px-3 compact:pt-2"
        inert={details.open}
      >
        {header && <div className="roomy:-mb-2 roomy:w-full">{header}</div>}
        <div className="roomy:contents compact:flex compact:flex-wrap compact:items-center compact:gap-2">
          {children}
        </div>
      </div>
      {/* On a phone a row of its own, 60 pixels high. It stays in view and in front of the details. */}
      <div className="roomy:contents compact:z-30 compact:mt-auto compact:flex compact:h-15 compact:shrink-0 compact:items-center compact:gap-2 compact:bg-inherit compact:px-3">
        <button
          ref={details.buttonRef}
          type="button"
          onClick={details.onToggle}
          aria-expanded={details.open}
          className={cn(
            'flex h-11 min-w-0 flex-1 items-center gap-2 rounded-md px-3 text-left text-sm roomy:hidden',
            'border border-neutral-300 bg-white text-neutral-700 dark:border-neutral-600 dark:bg-neutral-800 dark:text-neutral-200',
            'focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT',
          )}
        >
          <SlidersHorizontal className="size-4 shrink-0" aria-hidden="true" />
          <span className={cn(details.name && 'sr-only')}>{t('segmentEditor.details.open')}</span>
          {details.name && <span className="truncate font-medium">{details.name}</span>}
        </button>
        <button
          type="button"
          onClick={onSave}
          disabled={!canSave}
          aria-disabled={saving}
          className={cn(
            'ml-auto h-8 rounded-md px-3 text-xs font-medium text-white transition-colors shadow-sm compact:h-11 compact:px-5 compact:text-sm',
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

/** For a hint that says why something did not work. */
export const STATUS_WARNING = 'font-medium text-amber-700 dark:text-amber-400'

interface BarStatusProps {
  /** What to do next, or why it does not go on. */
  children: ReactNode
  warning: boolean
  /** Short figures at the end of the line. */
  aside?: ReactNode
}

/** The line above the tools that guides through a mode. */
export function BarStatus({ children, warning, aside }: BarStatusProps) {
  return (
    <div className="flex items-start gap-3 pb-1.5 text-xs">
      <p role="status" className={cn('flex-1', warning ? STATUS_WARNING : 'text-neutral-500 dark:text-neutral-400')}>
        {children}
      </p>
      {aside && <span className="shrink-0 tabular-nums text-neutral-600 dark:text-neutral-300">{aside}</span>}
    </div>
  )
}

/** The same hint for a mouse and for fingers. */
export function PointerText({ mouse, touch }: { mouse: string; touch: string }) {
  return (
    <>
      <span className="pointer-coarse:hidden">{mouse}</span>
      <span className="hidden pointer-coarse:inline">{touch}</span>
    </>
  )
}

interface BarButtonProps {
  icon?: ReactNode
  label: string
  /** The label this place shows at other times. The button is wide enough for both, so its neighbours stay put. */
  otherLabel?: string
  title?: string
  /** Shows only the icon on a phone, where the label has no room. */
  iconOnPhone?: boolean
  onClick: (e: MouseEvent) => void
  disabled?: boolean
}

export function BarButton({ icon, label, otherLabel, title = label, iconOnPhone, onClick, disabled }: BarButtonProps) {
  return (
    <button
      type="button"
      onClick={onClick}
      disabled={disabled}
      title={title}
      className={cn(
        'flex h-8 items-center justify-center gap-1.5 rounded-md px-2 text-xs [&>svg]:size-3.5',
        'bg-neutral-100 dark:bg-neutral-800 text-neutral-600 dark:text-neutral-300',
        'border border-neutral-200 dark:border-neutral-700',
        'transition-colors hover:bg-neutral-200 dark:hover:bg-neutral-700 hover:text-neutral-900 dark:hover:text-white',
        'focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT',
        'disabled:pointer-events-none disabled:opacity-40',
      )}
    >
      {icon}
      <span className={cn('grid text-left', iconOnPhone && 'compact:sr-only')}>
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
