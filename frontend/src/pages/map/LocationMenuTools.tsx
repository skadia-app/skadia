import { flushSync } from 'react-dom'
import { CalendarDays, Columns2, Layers, type LucideIcon } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { menuRow, Submenu, useSubmenu } from './LocationSubmenu'

export interface MapMenuTools {
  compare: { available: boolean; start: (view: 'maps' | 'periods') => void }
}

interface EntryProps {
  icon: LucideIcon
  label: string
  run: () => void
}

function Entry({ icon: Icon, label, run }: EntryProps) {
  return (
    <button type="button" className={menuRow} onClick={run}>
      <Icon aria-hidden="true" className="size-4 shrink-0" />
      {label}
    </button>
  )
}

/** The rows that start a tool of the map, in the location menu. */
export function LocationMenuTools({ close, compare }: MapMenuTools & { close: () => void }) {
  const { t } = useTranslation()
  const { rows, submenu } = useSubmenu()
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
    </div>
  )
}
