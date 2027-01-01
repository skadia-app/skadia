import { useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useClickOutside } from '@/hooks/useClickOutside'
import { useEscapeKey } from '@/hooks/useEscapeKey'
import { RELIEF_NOTICE } from '@/lib/reliefNotice'

/** The notice of the elevation model, behind a small mark in the corner of the picture. */
export function ReliefCredit() {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  const ref = useRef<HTMLDivElement>(null)
  useClickOutside(ref, () => setOpen(false), open)
  useEscapeKey(() => setOpen(false), open)

  return (
    <div ref={ref} className="absolute right-2 top-2 z-10 flex max-w-[calc(100%-1rem)] items-start gap-2">
      {open && (
        <p
          id="relief-notice"
          lang="en"
          className="max-w-sm rounded-lg bg-white/95 px-3 py-2 text-xs text-neutral-700 shadow-sm dark:bg-neutral-900/95 dark:text-neutral-300"
        >
          {RELIEF_NOTICE}
        </p>
      )}
      <button
        type="button"
        aria-label={t('dashboardPage.reliefSource')}
        aria-expanded={open}
        aria-controls={open ? 'relief-notice' : undefined}
        onClick={() => setOpen(value => !value)}
        className="flex h-8 w-8 shrink-0 cursor-pointer items-center justify-center rounded-full bg-white/60 text-sm text-neutral-800 hover:bg-white/90 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT dark:bg-neutral-950/50 dark:text-neutral-100 dark:hover:bg-neutral-950/80"
      >
        ©
      </button>
    </div>
  )
}
