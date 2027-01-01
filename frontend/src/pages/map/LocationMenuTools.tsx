import { useId } from 'react'
import { flushSync } from 'react-dom'
import { CalendarDays, Columns2, Layers, MapPinSearch, Mountain, Route, type LucideIcon } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { useCapabilities } from '@/hooks/useCapabilities'
import { summitCollectionAvailable } from '@/lib/deploymentCapabilities'
import { menuRow, Submenu, useSubmenu } from './LocationSubmenu'
import { areaModes } from './tourSearch/areaModes'
import type { SearchStart } from './tourSearch/useTourSearch'

export interface MapMenuTools {
  compare: { available: boolean; start: (view: 'maps' | 'periods') => void }
  search: { available: boolean; hint?: string; start: (tool: SearchStart) => void }
  summits: { available: boolean; open: () => void }
}

interface EntryProps {
  icon: LucideIcon
  label: string
  available?: boolean
  run: () => void
}

function Entry({ icon: Icon, label, available = true, run }: EntryProps) {
  return (
    <button type="button" className={menuRow} disabled={!available} onClick={run}>
      <Icon aria-hidden="true" className="size-4 shrink-0" />
      {label}
    </button>
  )
}

/** The rows that start a tool of the map, in the location menu. */
export function LocationMenuTools({ close, compare, search, summits }: MapMenuTools & { close: () => void }) {
  const { t } = useTranslation()
  const { data: capabilities } = useCapabilities()
  const { rows, submenu } = useSubmenu()
  const areaLabel = useId()
  // The closing menu returns the focus to the map. That has to be over before the tool takes it.
  const start = (tool: () => void) => () => {
    flushSync(close)
    tool()
  }

  return (
    <div ref={rows} className="py-1">
      <Submenu submenu={submenu} icon={Columns2} label={t('map.compare.title')} available={compare.available}>
        <Entry icon={Layers} label={t('map.compare.maps')} run={start(() => compare.start('maps'))} />
        <Entry icon={CalendarDays} label={t('map.compare.periods')} run={start(() => compare.start('periods'))} />
      </Submenu>
      <Submenu
        submenu={submenu}
        icon={MapPinSearch}
        label={t('map.tourSearch.title')}
        available={search.available}
        hint={search.hint}
      >
        <Entry icon={Route} label={t('map.tourSearch.passages.between')} run={start(() => search.start('passages'))} />
        <div
          role="group"
          aria-labelledby={areaLabel}
          className="mt-1 border-t border-neutral-200 dark:border-neutral-700 pt-1"
        >
          <p id={areaLabel} className="px-2.5 pt-1 text-xs text-neutral-600 dark:text-neutral-300">
            {t('map.tourSearch.passages.area')}
          </p>
          {areaModes.map(({ kind, icon }) => (
            <Entry key={kind} icon={icon} label={t('map.tourSearch.' + kind)} run={start(() => search.start(kind))} />
          ))}
        </div>
      </Submenu>
      {summitCollectionAvailable(capabilities) && (
        <Entry
          icon={Mountain}
          label={t('map.layers.summits.openCollection')}
          available={summits.available}
          run={start(summits.open)}
        />
      )}
    </div>
  )
}
