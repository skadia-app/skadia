import { type KeyboardEvent, useRef } from 'react'
import { useTranslation } from 'react-i18next'

/** The two ways to name a region: from the catalogue, or as a rectangle. */
export type RegionTab = 'catalog' | 'bbox'

const REGION_TABS: readonly RegionTab[] = ['catalog', 'bbox']

/** Id of the tab button of `tab`, for `aria-labelledby` of its panel. */
export function regionTabId(tabsId: string, tab: RegionTab): string {
  return `${tabsId}-tab-${tab}`
}

/** Id of the panel of `tab`. */
export function regionPanelId(tabsId: string, tab: RegionTab): string {
  return `${tabsId}-panel-${tab}`
}

/**
 * Tab list of a region dialog. WAI-ARIA tabs: arrows and Home/End move the
 * selection and the focus together. The panels use `regionPanelId` and
 * `regionTabId` with the same `tabsId`.
 */
export default function RegionTabList({
  tab,
  tabsId,
  onChange,
}: {
  tab: RegionTab
  tabsId: string
  onChange: (tab: RegionTab) => void
}) {
  const { t } = useTranslation()
  const tabRefs = useRef<Partial<Record<RegionTab, HTMLButtonElement | null>>>({})

  const onKeyDown = (e: KeyboardEvent<HTMLButtonElement>, current: RegionTab) => {
    const i = REGION_TABS.indexOf(current)
    let next: RegionTab | null = null
    if (e.key === 'ArrowRight') next = REGION_TABS[(i + 1) % REGION_TABS.length]
    else if (e.key === 'ArrowLeft') next = REGION_TABS[(i - 1 + REGION_TABS.length) % REGION_TABS.length]
    else if (e.key === 'Home') next = REGION_TABS[0]
    else if (e.key === 'End') next = REGION_TABS[REGION_TABS.length - 1]
    if (!next) return
    e.preventDefault()
    onChange(next)
    tabRefs.current[next]?.focus()
  }

  return (
    <div
      role="tablist"
      aria-label={t('geodata.dialog.tabsLabel')}
      className="flex gap-1 border-b border-neutral-200 dark:border-neutral-800"
    >
      {REGION_TABS.map(key => (
        <button
          key={key}
          ref={el => {
            tabRefs.current[key] = el
          }}
          type="button"
          role="tab"
          tabIndex={tab === key ? 0 : -1}
          onKeyDown={e => onKeyDown(e, key)}
          id={regionTabId(tabsId, key)}
          aria-selected={tab === key}
          aria-controls={regionPanelId(tabsId, key)}
          onClick={() => onChange(key)}
          className={`-mb-px border-b-2 px-3 py-1.5 text-sm font-medium cursor-pointer ${
            tab === key
              ? 'border-accent-DEFAULT text-neutral-900 dark:text-neutral-100'
              : 'border-transparent text-neutral-500 hover:text-neutral-800 dark:text-neutral-400 dark:hover:text-neutral-200'
          }`}
        >
          {key === 'catalog' ? t('geodata.dialog.tabCatalog') : t('geodata.dialog.tabBBox')}
        </button>
      ))}
    </div>
  )
}
