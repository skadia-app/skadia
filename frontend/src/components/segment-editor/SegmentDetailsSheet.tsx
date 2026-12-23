import type { ReactNode, RefObject } from 'react'
import { X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { cn } from '@/lib/utils'

interface SegmentDetailsSheetProps {
  /** On a wide screen the details are always visible. */
  open: boolean
  onClose: () => void
  sheetRef: RefObject<HTMLElement | null>
  children: ReactNode
}

/**
 * The details of the segment: a column beside the map, or on a phone a sheet
 * above it. Both are the same elements, so nothing typed is lost when the
 * screen is turned. The parent is the grid of `SegmentEditorModal`. The margin
 * below the sheet leaves the row for saving of `SegmentEditorBar` in view.
 */
export function SegmentDetailsSheet({ open, onClose, sheetRef, children }: SegmentDetailsSheetProps) {
  const { t } = useTranslation()
  return (
    <>
      {open && (
        <div
          aria-hidden="true"
          onClick={onClose}
          className="z-20 col-start-1 row-start-1 row-end-3 mb-15 bg-black/40 low:col-end-3 low:row-end-2 low:mb-0 roomy:hidden"
        />
      )}
      <section
        ref={sheetRef}
        tabIndex={-1}
        aria-label={t('segmentEditor.details.title')}
        className={cn(
          'flex min-h-0 flex-col focus:outline-none roomy:row-span-2',
          'compact:z-20 compact:col-start-1 compact:row-start-1 compact:row-end-3 compact:mb-15 compact:max-h-[calc(100%-5rem)] low:row-end-2 low:mb-0 low:max-h-full compact:self-end compact:overflow-hidden',
          'compact:rounded-t-2xl compact:bg-white compact:shadow-2xl compact:dark:bg-neutral-900',
          !open && 'compact:hidden',
        )}
      >
        <div className="flex items-center justify-between border-b border-neutral-200 py-1 pl-4 pr-1 dark:border-neutral-800 roomy:hidden">
          <h3 className="text-sm font-semibold">{t('segmentEditor.details.title')}</h3>
          <button
            type="button"
            onClick={onClose}
            aria-label={t('segmentEditor.details.close')}
            className="flex size-11 items-center justify-center rounded-md text-neutral-500 dark:text-neutral-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
          >
            <X className="size-5" aria-hidden="true" />
          </button>
        </div>
        <div className="flex min-h-0 flex-1 flex-col compact:block compact:overflow-y-auto compact:overscroll-contain">
          {children}
        </div>
      </section>
    </>
  )
}
