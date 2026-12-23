import { useNavigate, useSearchParams } from 'react-router-dom'
import type { WorkshopTarget, Notice } from '@/api/workshop'
import { workshopLocation } from './selection'
import { partActivityHref } from './partPresentation'

/** Location edits that open a notice in the maintenance tab of its equipment, or the account plan. */
function noticeLocation(n: Pick<Notice, 'kind' | 'id'>): Record<string, string | null> {
  return {
    tab: 'wear',
    care: n.kind === 'rotation' ? 'rotation' : n.kind === 'measurement' ? 'measurements' : 'tasks',
    focus: n.id,
    careFilter: 'all',
    activity: null,
    asOf: null,
  }
}

/** Location edits that open the page where the type of equipment is corrected. */
export const typeCheckLocation = { tab: 'review', activity: null, asOf: null }

function gearHref(id?: string, search = new URLSearchParams()) {
  const params = search.toString()
  return '/gear' + (id ? '/' + encodeURIComponent(id) : '') + (params ? '?' + params : '')
}

/** Address of a notice for pages outside the workshop, which carry no workshop period. */
export function workshopNoticeHref(n: Pick<Notice, 'kind' | 'id' | 'gearId'>): string {
  return gearHref(n.gearId, workshopLocation('', noticeLocation(n)))
}

/** Address of a gear or part in the workshop. */
export function workshopTargetHref({ kind, id }: WorkshopTarget) {
  return kind === 'part' ? gearHref(undefined, workshopLocation('', { tab: 'inventory', component: id })) : gearHref(id)
}

/** Address of an entry in the history of a gear or part. */
export function workshopHistoryHref({ kind, id }: WorkshopTarget, operationId?: string) {
  return gearHref(
    kind === 'gear' ? id : undefined,
    workshopLocation('', { tab: 'history', component: kind === 'part' ? id : null, focus: operationId ?? null }),
  )
}

/** What the address chooses for the comparison of two periods or parts, besides the page's range. */
export function comparisonSelection(search: URLSearchParams) {
  return {
    gear: search.get('equipment') || undefined,
    part: search.get('component') || undefined,
    secondFrom: search.get('secondFrom') || undefined,
    secondThrough: search.get('secondThrough') || undefined,
    position: search.get('position') || undefined,
  }
}

export function useWorkshopLinks(gearId?: string) {
  const navigate = useNavigate()
  const [search, setSearch] = useSearchParams()
  const tab = search.get('tab') || (gearId || search.has('component') ? 'components' : 'home')
  const partId = search.get('component') || undefined
  function edit(changes: Record<string, string | null>, replace = false) {
    setSearch(workshopLocation(search, changes), { preventScrollReset: true, replace })
  }
  function url(id?: string, changes: Record<string, string | null> = {}) {
    const next = new URLSearchParams()
    for (const key of ['period', 'from', 'through', 'asOf', 'activity']) {
      const value = search.get(key)
      if (value) next.set(key, value)
    }
    return gearHref(id, workshopLocation(next, changes))
  }
  function switchTab(value: string) {
    edit({
      tab: value,
      section: null,
      component: null,
      care: null,
      focus: null,
      careFilter: null,
      history: null,
      editor: null,
      position: null,
      unplaced: null,
      secondFrom: null,
      secondThrough: null,
    })
  }
  function openTarget(target: WorkshopTarget) {
    if (target.kind === 'gear') navigate(url(target.id))
    else if (target.kind === 'part')
      navigate(url(undefined, { tab: 'components', component: target.id, activity: null }))
  }
  function openNotice(n: Notice) {
    navigate(url(n.gearId, noticeLocation(n)))
  }
  function openAll(id?: string, filter = 'open') {
    navigate(url(id, { tab: 'wear', care: 'tasks', careFilter: filter, activity: null, asOf: null }))
  }
  const reviewLinks = {
    onPart: (id: string) => openTarget({ kind: 'part', id }),
    onGear: (id: string) => openTarget({ kind: 'gear', id }),
    onRules: () => navigate('/workshop/rules'),
    onActivity: (id: string) => navigate(partActivityHref(id)),
    onDocuments: () => navigate('/workshop/document-review'),
    onHistory: (kind: 'gear' | 'part', id: string, operationId?: string) =>
      navigate(
        url(kind === 'gear' ? id : undefined, {
          tab: 'history',
          component: kind === 'part' ? id : null,
          focus: operationId ?? null,
        }),
      ),
    onBookings: (gearId: string, postingId?: string) =>
      navigate(url(gearId, { tab: 'costs', component: null, focus: postingId ?? null })),
    onUnplaced: (gearId: string) => navigate(url(gearId, { tab: 'components', component: null, unplaced: '1' })),
    onTask: (gearId?: string, taskId?: string) =>
      navigate(url(gearId, { ...noticeLocation({ kind: 'task', id: taskId ?? '' }), focus: taskId ?? null })),
  }
  return { url, edit, switchTab, tab, partId, search, openTarget, openNotice, openAll, navigate, reviewLinks }
}

const overviewSections = ['sports', 'geometry']

/**
 * Rewrites an older equipment detail address to the tabs the page shows.
 * Returns null when the address is already current. `workshop` selects the
 * tabs of equipment kept in the workshop; otherwise the original tabs stay.
 */
export function normalizeDetailSearch(search: URLSearchParams, workshop: boolean): URLSearchParams | null {
  const next = new URLSearchParams(search)
  const part = next.get('part')
  if (part !== null) {
    next.delete('part')
    if (part && !next.get('component')) next.set('component', part)
    if (part && !next.get('tab')) next.set('tab', 'components')
  }
  const tab = next.get('tab')
  const section = next.get('section')
  if (workshop) {
    if (tab === 'overview' || tab === 'stammdaten') {
      next.set('tab', 'data')
    } else if (tab && overviewSections.includes(tab)) {
      next.set('tab', 'data')
      next.set('section', tab)
    } else if (!tab && section && overviewSections.includes(section)) {
      next.set('tab', 'data')
    }
  } else if (tab === 'overview' || tab === 'data' || tab === 'history' || tab === 'costs') {
    next.delete('tab')
    if ((tab === 'overview' || tab === 'data') && section && overviewSections.includes(section))
      next.set('tab', section)
    next.delete('section')
  } else if (!tab && section) {
    if (overviewSections.includes(section)) next.set('tab', section)
    next.delete('section')
  }
  return next.toString() === search.toString() ? null : next
}
