import { useTranslation } from 'react-i18next'
import type { WorkshopQuery, CareSection } from '@/api/workshop'
import { noticeFilters } from './maintenance/noticeState'
import type { CareView, MaintenanceProps } from './maintenance/types'
import type { useWorkshopSelection } from './selection'
import { useRecords } from './useRecords'
import type { useWorkshopLinks } from './workshopLinks'
import { LoadFailed, Loading } from './readState'

/**
 * The lists of a maintenance plan with their tab, filter and focus from the
 * address, for one piece of equipment as for the whole account. Tasks and
 * warnings are "as of today"; the log and the readings follow the range.
 */
export function useCareRecords(
  scope: Pick<WorkshopQuery, 'view' | 'gear'>,
  views: readonly CareView[],
  selection: ReturnType<typeof useWorkshopSelection>,
  links: Pick<ReturnType<typeof useWorkshopLinks>, 'search' | 'edit'>,
) {
  const { t } = useTranslation()
  const tab = views.find(view => view === links.search.get('care')) ?? 'tasks'
  const filter = noticeFilters.find(name => name === links.search.get('careFilter')) ?? 'all'
  const ranged = { ...scope, ...selection.range }
  const valid = selection.rangeValid && selection.asOfValid
  const notices = useRecords({ ...scope, section: 'notices', maintenance: filter }, tab === 'tasks')
  const events = useRecords({ ...ranged, section: 'events' }, valid && tab === 'log')
  const points = useRecords({ ...ranged, section: 'points' }, valid && tab === 'measurements')
  const sections = { notices, events, points }
  const active = tab === 'tasks' ? notices : tab === 'log' ? events : tab === 'measurements' ? points : undefined
  const waiting = active && !active.view
  return {
    tab,
    filter,
    focusId: links.search.get('focus') || undefined,
    notices: notices.view?.notices,
    events: events.view?.events,
    points: points.view?.points,
    onFilterChange: value => links.edit({ careFilter: value === 'all' ? null : value, focus: null }, true),
    onTabChange: value => links.edit({ care: value === 'tasks' ? null : value, focus: null }),
    hasMore: { notices: !!notices.more, events: !!events.more, points: !!points.more },
    onLoadMore: (section: CareSection) => sections[section].load(),
    loading: waiting && active.pending && !active.failed,
    listStatus: !waiting ? undefined : active.failed ? (
      <LoadFailed onRetry={active.retry} />
    ) : active.pending ? (
      <Loading text={t(`workshop.care.loading.${tab as Exclude<CareView, 'rotation'>}`)} />
    ) : undefined,
  } satisfies Partial<MaintenanceProps>
}
