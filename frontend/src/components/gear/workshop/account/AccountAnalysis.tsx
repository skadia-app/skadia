import type { WorkshopRow, WorkshopView } from '@/api/workshop'
import { useTranslation } from 'react-i18next'
import { WorkshopComparisons } from '../costs/WorkshopComparisons'
import { mutedClass } from '../controls'
import type { useWorkshopSelection } from '../selection'
import { comparisonSelection, type useWorkshopLinks } from '../workshopLinks'

export interface AccountAnalysisProps {
  head: WorkshopView
  /** Equipment and parts the comparison can be made for. */
  rows: readonly WorkshopRow[]
  selection: ReturnType<typeof useWorkshopSelection>
  links: ReturnType<typeof useWorkshopLinks>
  /** Nothing recorded yet: one note replaces the empty comparison form. */
  empty?: boolean
}

/** Usage of equipment or parts in two periods and the lifetimes of parts, across the account. */
export function AccountAnalysis({ head, rows, selection, links, empty }: AccountAnalysisProps) {
  const { t } = useTranslation()
  const { from, through } = selection.range

  if (empty) return <p className={mutedClass}>{t('workshop.home.emptyAnalysis')}</p>

  return (
    <WorkshopComparisons
      rows={rows}
      zone={head.zone}
      query={{ ...comparisonSelection(links.search), from, through }}
      onPositionClear={() => links.edit({ position: null }, true)}
      onTargetSelect={target =>
        target.kind === 'gear'
          ? links.navigate(links.url(target.id))
          : links.edit({ tab: 'inventory', component: target.id })
      }
    />
  )
}
