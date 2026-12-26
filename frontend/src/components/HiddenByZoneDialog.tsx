import { useId } from 'react'
import { Link } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import type { HiddenByZone } from '@/api/privacy'
import { ModalShell } from '@/components/ui/ModalShell'

/** Where the user finds each kind again: the page of one, and the list of all private ones. */
const KINDS = [
  { kind: 'segments', page: '/segments/', list: '/segments?zone_hidden=true' },
  { kind: 'places', page: '/objects/place/', list: '/objects?own_private=true' },
  { kind: 'regions', page: '/objects/region/', list: '/objects?own_private=true' },
] as const

/** Names what a saved private zone has just made private. */
export function HiddenByZoneDialog({ hidden, onClose }: { hidden: HiddenByZone; onClose: () => void }) {
  const { t } = useTranslation()
  const titleId = useId()

  return (
    <ModalShell
      onClose={onClose}
      maxWidth="max-w-md"
      className="mx-3 flex max-h-[90dvh] w-full flex-col"
      ariaLabelledBy={titleId}
    >
      <h2 id={titleId} className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
        {t('privacyZones.hiddenByZone.title')}
      </h2>
      <p className="mt-2 text-sm text-neutral-600 dark:text-neutral-400">{t('privacyZones.hiddenByZone.message')}</p>
      <div className="mt-4 min-h-0 space-y-4 overflow-y-auto">
        {KINDS.filter(({ kind }) => hidden[kind].length > 0).map(({ kind, page, list }) => {
          const heading = t(`privacyZones.hiddenByZone.${kind}`, { count: hidden[kind].length })
          const showInList = t('privacyZones.hiddenByZone.showInList')
          return (
            <section key={kind}>
              <div className="flex items-baseline justify-between gap-3">
                <h3 className="text-sm font-medium text-neutral-900 dark:text-neutral-100">{heading}</h3>
                <Link
                  to={list}
                  aria-label={`${showInList}: ${heading}`}
                  className="shrink-0 text-xs text-accent-DEFAULT hover:text-accent-600 transition-colors"
                >
                  {showInList}
                </Link>
              </div>
              <ul className="mt-1.5 rounded-lg border border-neutral-200 dark:border-neutral-800 divide-y divide-neutral-200 dark:divide-neutral-800">
                {hidden[kind].map(({ id, name }) => (
                  <li key={id}>
                    <Link
                      to={page + id}
                      className="block px-3 py-2 text-sm text-accent-DEFAULT hover:bg-neutral-50 dark:hover:bg-neutral-800 break-words transition-colors"
                    >
                      {name}
                    </Link>
                  </li>
                ))}
              </ul>
            </section>
          )
        })}
      </div>
      <div className="mt-4 flex justify-end">
        <button
          type="button"
          onClick={onClose}
          className="cursor-pointer rounded-lg bg-accent-DEFAULT px-4 py-2 text-sm font-medium text-white hover:bg-accent-600 transition-colors"
        >
          {t('common.close')}
        </button>
      </div>
    </ModalShell>
  )
}
