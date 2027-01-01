import { useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useClickOutside } from '@/hooks/useClickOutside'
import { useEscapeKey } from '@/hooks/useEscapeKey'
import { RELIEF_NOTICE } from '@/lib/reliefNotice'

const MAP_COPYRIGHT = 'https://www.openstreetmap.org/copyright'
const word = 'rounded hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT'

/** Where the map and the terrain come from, as far as they are shown. */
export function PictureCredit({ map, relief }: { map: boolean; relief: boolean }) {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  const ref = useRef<HTMLDivElement>(null)
  useClickOutside(ref, () => setOpen(false), open)
  useEscapeKey(() => setOpen(false), open)
  if (!map && !relief) return null

  return (
    <div
      ref={ref}
      className="absolute right-2.5 top-2.5 z-10 flex max-w-[calc(100%-1.25rem)] flex-col items-end gap-1.5"
    >
      <p className="rounded-md bg-white/80 px-2 text-[11px]/5 text-neutral-900 dark:bg-neutral-950/75 dark:text-neutral-100">
        {map && (
          <a href={MAP_COPYRIGHT} target="_blank" rel="noreferrer" className={word}>
            © OpenStreetMap
          </a>
        )}
        {map && relief && ', '}
        {relief && (
          <button
            type="button"
            title={t('dashboardPage.reliefSource')}
            aria-expanded={open}
            aria-controls={open ? 'relief-notice' : undefined}
            onClick={() => setOpen(value => !value)}
            className={`cursor-pointer ${word}`}
          >
            {map ? 'Copernicus' : '© Copernicus'}
          </button>
        )}
      </p>
      {relief && open && (
        <p
          id="relief-notice"
          lang="en"
          className="max-w-sm rounded-lg bg-white/95 px-3 py-2 text-xs text-neutral-700 shadow-sm dark:bg-neutral-900/95 dark:text-neutral-300"
        >
          {RELIEF_NOTICE}
        </p>
      )}
    </div>
  )
}
