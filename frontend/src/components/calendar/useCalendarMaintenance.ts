import { useMemo, useState } from 'react'
import { useWorkshop, useWorkshopPages, type Notice } from '@/api/workshop'
import { WORKSHOP_PAGE_LIMIT } from '@/api/workshopGuard'
import { workshopDay } from '@/components/gear/workshop/dates'
import { useDuplicateNameDetails } from '@/components/gear/workshop/equipmentNames'
import { useAllPages, useRecords } from '@/components/gear/workshop/useRecords'
import { maintenanceEntries } from './maintenanceEntries'

const storageKey = 'skadia-cal-maintenance'

function readShown() {
  try {
    return localStorage.getItem(storageKey) !== 'false'
  } catch {
    return true
  }
}

/**
 * Maintenance of the account's workshop for the calendar. Accounts whose
 * workshop is not active get nothing and no toggle. The notice board covers
 * the whole account, so one read serves every calendar range.
 */
export function useCalendarMaintenance() {
  const [shown, setShown] = useState(readShown)
  // Same request as the equipment page, so its cached answer is reused.
  const head = useWorkshop({ view: 'inventory', limit: 1 })
  const active = head.data?.activated === true
  const pages = useWorkshopPages(
    { view: 'inventory', section: 'notices', maintenance: 'all', limit: WORKSHOP_PAGE_LIMIT },
    active && shown,
  )
  // Equipment of the account, so that two pieces with the same name can be told apart.
  const equipment = useRecords({ view: 'inventory', kind: 'gear', section: 'items' }, active && shown, true)
  const nameDetails = useDuplicateNameDetails(
    (equipment.view?.items ?? []).map(row => ({
      id: row.target.id,
      name: row.name,
      brand: row.brand,
      model: row.model,
    })),
  )
  // The helper answers with a new map on every render; key the entries on its content instead.
  const detailKey = JSON.stringify([...nameDetails])
  useAllPages(pages, active && shown)

  const data = pages.data
  // Accounts that never chose a workshop zone are evaluated in UTC. Today has to come from the same zone as the
  // windows; near midnight the browser can be a day off.
  const zone = data?.pages[0]?.zone || 'UTC'
  const today = workshopDay(zone)
  const entries = useMemo(() => {
    if (!data) return []
    const notices: Notice[] = data.pages.flatMap(page => page.notices?.rows ?? [])
    const details = new Map<string, string>(JSON.parse(detailKey))
    return maintenanceEntries(notices, zone, today).map(entry => {
      const { gearId, gearName } = entry.notice
      const detail = gearId ? details.get(gearId) : undefined
      return { ...entry, equipment: gearName && detail ? `${gearName} · ${detail}` : gearName }
    })
  }, [data, zone, today, detailKey])

  function toggle() {
    setShown(prev => {
      const next = !prev
      try {
        localStorage.setItem(storageKey, String(next))
      } catch {}
      return next
    })
  }

  return { active, shown, toggle, entries: active && shown ? entries : [] }
}
