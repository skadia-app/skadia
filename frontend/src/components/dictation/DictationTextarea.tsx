import { type ComponentProps, useState } from 'react'
import { cn } from '@/lib/utils'
import { DictationButton } from './DictationButton'
import { useDictation } from './dictationContext'

interface DictationTextareaProps extends Omit<ComponentProps<'textarea'>, 'ref'> {
  /** For the place of the field in its surroundings, e.g. `flex-1`. */
  wrapperClassName?: string
}

/** A text area for longer texts, with the microphone in its lower corner. */
export function DictationTextarea({ className, wrapperClassName, ...props }: DictationTextareaProps) {
  const [field, setField] = useState<HTMLTextAreaElement | null>(null)
  const dictation = useDictation()
  const shown = dictation !== null && (dictation.availability !== 'hidden' || dictation.dictations.length > 0)
  return (
    <span className={cn('relative block', wrapperClassName)}>
      <textarea {...props} ref={setField} className={cn('block', className, shown && 'pb-10')} />
      <span className="absolute right-4 bottom-1">
        <DictationButton field={field} disabled={props.disabled} />
      </span>
    </span>
  )
}
