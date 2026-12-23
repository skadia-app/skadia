import { Check } from 'lucide-react'
import { cn } from '@/lib/utils'

interface SportChoiceCardProps {
  /** Where the sport comes from. */
  caption: string
  sport: string
  /** What choosing the card does when it does not apply the sport as is. */
  hint?: string
  onClick: () => void
  disabled?: boolean
  /** Set when the card is one option of a selection that is applied later. */
  selected?: boolean
  /** Set when the card opens a narrowed list; true while the list shows its family. */
  focused?: boolean
  className?: string
}

/** One answer to the question which sport an activity has. */
export function SportChoiceCard({
  caption,
  sport,
  hint,
  onClick,
  disabled,
  selected,
  focused,
  className,
}: SportChoiceCardProps) {
  return (
    <button
      type="button"
      onClick={onClick}
      disabled={disabled}
      aria-pressed={selected}
      aria-expanded={focused}
      className={cn(
        'relative flex min-w-0 cursor-pointer flex-col items-start justify-start rounded-lg border px-3 py-2 text-left transition-colors',
        'focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT',
        'disabled:cursor-not-allowed disabled:opacity-50',
        selected
          ? 'border-accent-DEFAULT bg-accent-DEFAULT/10 dark:bg-accent-DEFAULT/15'
          : focused
            ? 'border-dashed border-accent-DEFAULT'
            : 'border-neutral-300 hover:border-neutral-400 hover:bg-neutral-50 dark:border-neutral-700 dark:hover:border-neutral-600 dark:hover:bg-neutral-800/60',
        className,
      )}
    >
      <span className="block pr-5 text-xs text-neutral-500 dark:text-neutral-400">{caption}</span>{' '}
      <span className="block text-sm font-medium break-words text-neutral-900 dark:text-neutral-100">{sport}</span>
      {hint && ' '}
      {hint && <span className="mt-0.5 block text-xs text-accent-DEFAULT">{hint}</span>}
      {selected && <Check className="absolute top-2 right-2 h-4 w-4 text-accent-DEFAULT" aria-hidden="true" />}
    </button>
  )
}
