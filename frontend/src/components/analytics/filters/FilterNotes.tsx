import FilterNotAppliedBadge from './FilterNotAppliedBadge'
import { FILTER_SUPPORT, isUnfilteredTab, type FilterSupport, type FilterTab } from './filterSupport'

interface NoteProps {
  className?: string
}

/** The one note of a tab on which no analysis applies the filter. */
export function TabFilterNote({ tab, className }: NoteProps & { tab: FilterTab }) {
  return isUnfilteredTab(tab) ? <FilterNotAppliedBadge className={className} /> : null
}

/** The note on one analysis of a tab that otherwise applies the filter. */
export function PanelFilterNote<Tab extends FilterTab>({
  tab,
  panel,
  className,
}: NoteProps & { tab: Tab; panel: keyof (typeof FILTER_SUPPORT)[Tab] & string }) {
  const support = (FILTER_SUPPORT[tab] as Record<string, FilterSupport>)[panel]
  if (support !== 'none' || isUnfilteredTab(tab)) return null
  return <FilterNotAppliedBadge className={className} />
}
