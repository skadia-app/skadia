import type { Activity, ActivityCounting, CountingArea } from '@/api/types'
import { COUNTING_AREAS } from '@/lib/ruleCatalog.generated'

type CountingSource = Pick<Activity, 'counting' | 'counting_inherited'> & Partial<Pick<Activity, 'is_virtual'>>

function locked(activity: CountingSource, area: CountingArea): boolean {
  return (area === 'heatmap' && !!activity.is_virtual) || !!activity.counting_inherited?.[area]?.length
}

export function countsInArea(activity: CountingSource, area: CountingArea): boolean {
  return !locked(activity, area) && activity.counting?.[area] !== false
}

/**
 * The draft holds only explicit changes. An untouched switch follows a refreshed
 * detail, even while the user is editing other fields. The server applies and
 * lifts the automatic heatmap exclusion when the virtual flag changes.
 */
export function countingEditor(activity: Activity, changes: Partial<ActivityCounting>, isVirtual: boolean) {
  const draft = { ...activity, is_virtual: isVirtual }
  const patch: Partial<ActivityCounting> = {}
  const areas = COUNTING_AREAS.map(area => {
    const disabled = locked(draft, area)
    const original = area === 'heatmap' && activity.is_virtual ? true : activity.counting?.[area] !== false
    const choice = changes[area] ?? original
    if (!disabled && choice !== original) patch[area] = choice
    return { area, disabled, checked: !disabled && choice }
  })

  const available = areas.filter(row => row.area !== 'gear' && !row.disabled)
  const enabled = available.filter(row => row.checked).length
  const master = {
    disabled: available.length === 0,
    checked: enabled > 0 && enabled === available.length,
    partial: enabled > 0 && enabled < available.length,
    toggle(checked: boolean) {
      const next = { ...changes }
      for (const row of areas) {
        if (!row.disabled && (checked || row.area !== 'gear')) next[row.area] = checked
      }
      return next
    },
  }
  return { areas, master, patch }
}
