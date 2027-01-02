import { cn } from '@/lib/utils'
import type { ConfirmText } from './confirmFormat'
import RuleConfirmationPreview from './RuleConfirmationPreview'

interface ConfirmationPreviewProps extends Pick<ConfirmText, 'previewText' | 'rulePreview'> {
  id?: string
  /** On the amber card of an open question. */
  highlighted?: boolean
}

/** What a change would do, in the chat as well as for changes of connected programs. */
export default function ConfirmationPreview({ previewText, rulePreview, id, highlighted }: ConfirmationPreviewProps) {
  if (rulePreview) {
    return (
      <div id={id}>
        <RuleConfirmationPreview preview={rulePreview} />
      </div>
    )
  }
  if (!previewText) return null
  return (
    <pre
      id={id}
      className={cn(
        'mt-2 max-h-48 overflow-auto whitespace-pre-wrap break-words rounded-md border bg-white/80 p-2 text-[11px] leading-4 text-neutral-700 dark:bg-neutral-950/60 dark:text-neutral-200',
        highlighted ? 'border-amber-200 dark:border-amber-900/70' : 'border-neutral-200 dark:border-neutral-700',
      )}
    >
      {previewText}
    </pre>
  )
}
