import { type FormEventHandler, type ReactNode, useId } from 'react'
import { useTranslation } from 'react-i18next'

const focus = 'focus-visible:outline-2 focus-visible:outline-accent-DEFAULT'
// Buttons, selects and inputs in one row share a height; a select or a bare icon alone would be lower.
const height = 'min-h-8.5'
const button = `inline-flex ${height} cursor-pointer items-center justify-center gap-1.5 rounded-lg py-1.5 text-sm ${focus} disabled:cursor-not-allowed disabled:opacity-50`

export const inputClass = `block ${height} w-full min-w-0 rounded-lg border border-neutral-300 bg-white px-2.5 py-1.5 text-sm font-normal text-neutral-900 ${focus} disabled:opacity-50 dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-100`
/** A label above its field; the grid keeps the same distance for bare text, inputs and selects. */
export const fieldClass = 'grid min-w-0 content-start gap-1 text-sm font-medium'
export const primaryClass = `${button} bg-accent-DEFAULT px-3 font-medium text-white hover:bg-accent-600`
const destructiveClass = `${button} bg-rose-600 px-3 font-medium text-white hover:bg-rose-700`
export const secondaryClass = `${button} border border-neutral-300 px-2.5 hover:bg-neutral-100 dark:border-neutral-700 dark:hover:bg-neutral-800`
/** A link within text, in the size of that text. */
export const inlineLinkClass = `cursor-pointer rounded text-accent-DEFAULT hover:underline ${focus}`
export const linkClass = `text-sm ${inlineLinkClass}`
/** A quiet action, with room for an icon before its text. */
export const linkButtonClass = `inline-flex items-center gap-1 py-1 font-medium ${linkClass}`
export const mutedClass = 'text-sm text-neutral-600 dark:text-neutral-400'

/** The buttons that end a form. They stay in view at the lower edge while a long form scrolls. */
export function FormFooter({ children }: { children: ReactNode }) {
  return (
    <div className="sticky bottom-0 z-10 -mx-1 flex flex-wrap items-center justify-end gap-2 border-t border-neutral-200 bg-white px-1 py-3 dark:border-neutral-700 dark:bg-neutral-900">
      {children}
    </div>
  )
}

/**
 * The button that goes on, with the reason that still keeps it off beside it. There is no other way to switch it off:
 * a button that is off without a word leaves the user guessing.
 */
export function PrimaryAction({
  problem,
  label,
  busy,
  destructive,
  hidden,
  onAction,
  children,
}: {
  problem: string | undefined
  /** What the button does; without one it leads to the preview. */
  label?: ReactNode
  /** Replaces the label while the button is at work and cannot be used again. */
  busy?: string | false
  destructive?: boolean
  /** Leaves the button out while there is nothing to go on with. The further buttons stay the same elements. */
  hidden?: boolean
  /** Without it the button submits its form. */
  onAction?: () => void
  /** Further buttons, between the reason and the primary one. */
  children?: ReactNode
}) {
  const { t } = useTranslation()
  const problemId = useId()
  return (
    <>
      <p
        id={problemId}
        role="status"
        className={`me-auto min-w-0 flex-1 wrap-anywhere not-empty:basis-full sm:not-empty:basis-48 ${mutedClass}`}
      >
        {problem}
      </p>
      {children}
      {!hidden && (
        <button
          type={onAction ? 'button' : 'submit'}
          disabled={!!busy || !!problem}
          aria-describedby={problem ? problemId : undefined}
          className={`${destructive ? destructiveClass : primaryClass} wrap-anywhere`}
          onClick={onAction}
        >
          {busy || (label ?? t('workshop.editor.review'))}
        </button>
      )}
    </>
  )
}

/** The buttons that end a form: the way back and the one that goes on. */
export function FormActions({
  closeLabel,
  onClose,
  ...action
}: Omit<Parameters<typeof PrimaryAction>[0], 'children'> & { closeLabel?: string; onClose: () => void }) {
  const { t } = useTranslation()
  return (
    <FormFooter>
      <PrimaryAction {...action}>
        <button type="button" className={secondaryClass} onClick={onClose}>
          {closeLabel ?? t('gearPages.actions.cancel')}
        </button>
      </PrimaryAction>
    </FormFooter>
  )
}

export function CareForm({
  children,
  onSubmit,
  problem,
  ...actions
}: {
  children: ReactNode
  /** Why the entries cannot be saved yet; shown beside the button, which stays off as long as there is one. */
  problem?: string
  onSubmit: FormEventHandler<HTMLFormElement>
  onClose: () => void
  destructive?: boolean
  closeLabel?: string
}) {
  return (
    <form className="space-y-4" onSubmit={onSubmit}>
      {children}
      <FormActions {...actions} problem={problem} />
    </form>
  )
}

// Segmented control (shared look of the app's segmented toggles).
export const partSegment = 'flex w-fit max-w-full gap-0.5 rounded-lg bg-neutral-100 p-0.5 text-sm dark:bg-neutral-800'

export function partSegmentItem(active: boolean) {
  return `inline-flex cursor-pointer items-center justify-center gap-1.5 whitespace-nowrap rounded-md px-2.5 py-1 transition-colors focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent-DEFAULT ${
    active
      ? 'bg-white font-medium text-neutral-900 shadow-sm dark:bg-neutral-600 dark:text-white'
      : 'text-neutral-600 hover:text-neutral-900 dark:text-neutral-300 dark:hover:text-white'
  }`
}
