import { Redo2, Undo2 } from 'lucide-react'
import { cn } from '@/lib/utils'

export interface UndoControls {
  onUndo: () => void
  onRedo: () => void
  canUndo: boolean
  canRedo: boolean
  /** Translated tooltip and accessible name, ideally with the step, such as "Undo: point moved". */
  undoText: string
  redoText: string
}

interface UndoRedoButtonsProps extends UndoControls {
  /** Side by side by default; pass `flex-col` to stack the buttons. */
  className?: string
}

export function UndoRedoButtons({
  onUndo,
  onRedo,
  canUndo,
  canRedo,
  undoText,
  redoText,
  className,
}: UndoRedoButtonsProps) {
  return (
    <div
      className={cn(
        'inline-flex rounded-lg border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-900',
        className,
      )}
    >
      <HistoryButton icon={Undo2} text={undoText} available={canUndo} onClick={onUndo} />
      <HistoryButton icon={Redo2} text={redoText} available={canRedo} onClick={onRedo} />
    </div>
  )
}

interface HistoryButtonProps {
  icon: typeof Undo2
  text: string
  available: boolean
  onClick: () => void
}

// aria-disabled instead of disabled: a button that becomes unavailable by its
// own click keeps the focus, so the keyboard shortcuts keep working.
function HistoryButton({ icon: Icon, text, available, onClick }: HistoryButtonProps) {
  return (
    <button
      type="button"
      title={text}
      aria-label={text}
      aria-disabled={!available}
      onClick={() => {
        if (available) onClick()
      }}
      className={cn(
        'flex size-8 pointer-coarse:size-11 items-center justify-center rounded-md text-neutral-700 dark:text-neutral-300 transition-colors',
        'focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-accent-DEFAULT',
        available ? 'cursor-pointer hover:bg-neutral-100 dark:hover:bg-neutral-800' : 'cursor-not-allowed opacity-50',
      )}
    >
      <Icon className="size-4" aria-hidden="true" />
    </button>
  )
}
