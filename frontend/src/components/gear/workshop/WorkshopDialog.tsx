import { ArrowLeft, X } from 'lucide-react'
import {
  createContext,
  useContext,
  useId,
  useRef,
  useState,
  type FormEvent,
  type KeyboardEvent,
  type MouseEvent,
  type ReactNode,
} from 'react'
import { useTranslation } from 'react-i18next'
import ConfirmModal from '@/components/ConfirmModal'
import { ModalShell } from '@/components/ui/ModalShell'
import { cn } from '@/lib/utils'

const LeaveContext = createContext<(leave: () => void) => void>(leave => leave())

/** Leads out of the surrounding dialog, after a question if entries would be lost; outside a dialog at once. */
export const useLeaveDialog = () => useContext(LeaveContext)

/** Whether the event changes an entry. Buttons that do so carry `data-edits`; typing in a search changes nothing. */
function changesEntries(event: FormEvent | KeyboardEvent | MouseEvent) {
  const target = event.target
  if (!(target instanceof Element)) return false
  if (event.type === 'click') return !!target.closest('[role=option],[data-edits]')
  if ('key' in event)
    return (event.key === 'Enter' || event.key === 'Tab') && target.matches('[role=combobox][aria-activedescendant]')
  return !target.matches('input[type=search]')
}

/**
 * A workshop editor dialog: centred on wide screens, a full-height sheet on
 * narrow ones with a sticky title bar whose back arrow closes it. Once an
 * entry was changed, closing it any other way than with its own buttons and
 * following a link in it ask first.
 */
export function WorkshopDialog({
  title,
  maxWidth = 'max-w-lg',
  edited = false,
  onClose,
  children,
}: {
  title: ReactNode
  maxWidth?: string
  /** The dialog opens with entries that are not saved yet. */
  edited?: boolean
  onClose: () => void
  children: ReactNode
}) {
  const { t } = useTranslation()
  const titleId = useId()
  const changed = useRef(edited)
  const leaving = useRef(false)
  const [asking, setAsking] = useState<{ leave: () => void }>()
  const leaveWith = (leave: () => void) => (changed.current ? setAsking({ leave }) : leave())
  const close = () => leaveWith(onClose)
  const track = (event: FormEvent | KeyboardEvent | MouseEvent) => {
    if (changesEntries(event)) changed.current = true
  }
  function followLink(event: MouseEvent) {
    const link = event.target instanceof Element ? event.target.closest<HTMLAnchorElement>('a[href]') : null
    const elsewhere = event.metaKey || event.ctrlKey || event.shiftKey || (link?.target && link.target !== '_self')
    if (!link || elsewhere || link.hasAttribute('download') || !changed.current || leaving.current) return
    event.preventDefault()
    event.stopPropagation()
    setAsking({
      leave: () => {
        leaving.current = true
        link.click()
        leaving.current = false
      },
    })
  }
  return (
    <LeaveContext value={leaveWith}>
      <ModalShell
        onClose={close}
        ariaLabelledBy={titleId}
        maxWidth={maxWidth}
        className={cn(
          // A field reached by keyboard stops clear of the title bar and of the form's buttons.
          'h-dvh max-h-dvh w-full scroll-pt-16 scroll-pb-20 overflow-y-auto rounded-none border-0 p-0',
          'sm:mx-3 sm:h-auto sm:max-h-[92dvh] sm:rounded-xl sm:border',
        )}
      >
        <div className="sticky top-0 z-10 flex items-center gap-2 border-b border-neutral-200 bg-white px-2 py-2 sm:static sm:border-0 sm:bg-transparent sm:px-6 sm:pt-6 sm:pb-0 dark:border-neutral-800 dark:bg-neutral-900 sm:dark:bg-transparent">
          <button
            type="button"
            onClick={close}
            aria-label={t('common.close')}
            className="inline-flex size-9 shrink-0 cursor-pointer items-center justify-center rounded-lg text-neutral-600 hover:bg-neutral-100 focus-visible:ring-2 focus-visible:ring-accent-DEFAULT sm:order-last sm:ml-auto dark:text-neutral-300 dark:hover:bg-neutral-800"
          >
            <ArrowLeft className="size-5 sm:hidden" aria-hidden="true" />
            <X className="hidden size-5 sm:block" aria-hidden="true" />
          </button>
          <h2 id={titleId} className="wrap-anywhere min-w-0 text-lg font-semibold sm:text-xl">
            {title}
          </h2>
        </div>
        <div
          className="space-y-4 p-4 sm:p-6 sm:pt-4"
          onChange={track}
          onClick={track}
          onKeyDownCapture={track}
          onClickCapture={followLink}
        >
          {children}
        </div>
      </ModalShell>
      {asking && (
        <ConfirmModal
          title={t('workshop.changes.unsaved.title')}
          message={t('workshop.changes.unsaved.message')}
          confirmLabel={t('workshop.catalog.discardConfirm')}
          cancelLabel={t('workshop.catalog.discardCancel')}
          onClose={() => setAsking(undefined)}
          onConfirm={() => {
            setAsking(undefined)
            asking.leave()
          }}
        />
      )}
    </LeaveContext>
  )
}
