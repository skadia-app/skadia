import { useEffect, useState } from 'react'
import type { WorkshopMetric, WorkshopMount } from '@/api/workshop'
import { readingMetrics } from '@/lib/gearUsageMetrics'
import { useMediaQuery } from '@/hooks/useMediaQuery'
import { useCompactScreen } from './compactScreen'

export const partLayouts = ['groups', 'table', 'split'] as const
export type PartLayout = (typeof partLayouts)[number]
export const mountFilters: WorkshopMount[] = ['current', 'period', 'former', 'asOf']

// Without a stored layout, wide screens open parts next to the list.
type PartPreferences = { layout?: PartLayout; collapsed: string[]; metrics?: WorkshopMetric[]; mount?: WorkshopMount }

function readPartPreferences(key: string): PartPreferences {
  try {
    const stored = JSON.parse(localStorage.getItem(key) ?? '{}') as Partial<PartPreferences> | null
    const layout = stored?.layout
    const mount = stored?.mount
    return {
      layout: layout && partLayouts.includes(layout) ? layout : undefined,
      collapsed: Array.isArray(stored?.collapsed) ? stored.collapsed.filter(key => typeof key === 'string') : [],
      metrics: Array.isArray(stored?.metrics)
        ? stored.metrics.filter(metric => readingMetrics.includes(metric))
        : undefined,
      mount: mount && (mount === 'all' || mountFilters.includes(mount)) ? mount : undefined,
    }
  } catch {
    return { collapsed: [] }
  }
}

export function usePartPreferences(storageKey: string) {
  const [prefs, setPrefs] = useState(() => readPartPreferences(storageKey))
  const wide = useMediaQuery('(min-width: 64rem)')
  const compact = useCompactScreen()
  const storedLayout = compact && prefs.layout === 'split' ? undefined : prefs.layout
  const layout = storedLayout ?? (wide ? 'split' : 'groups')
  useEffect(() => {
    try {
      localStorage.setItem(storageKey, JSON.stringify(prefs))
    } catch {
      /* Preferences still work in memory. */
    }
  }, [storageKey, prefs])
  return { prefs, setPrefs, layout, compact, wide }
}
