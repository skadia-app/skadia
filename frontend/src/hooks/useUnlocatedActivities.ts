import { useMemo, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { fetchActivities } from '@/api/activities'
import { displayActivityTitle } from '@/lib/activityTitle'

/** Activities without GPS and without an assigned location, with the filters and the selection of their list. */
export function useUnlocatedActivities() {
  const [search, setSearch] = useState('')
  const [sportFilter, setSportFilter] = useState('')
  const [selectedIds, setSelectedIds] = useState<Set<string>>(new Set())

  const { data: activitiesData, isLoading } = useQuery({
    queryKey: ['unlocated-activities'],
    queryFn: () => fetchActivities(undefined, 100, undefined, undefined, { hasGPS: false, hasLocation: false }),
  })
  const activities = activitiesData?.activities ?? []

  // Client-side filtering
  const filtered = useMemo(() => {
    return activities.filter(act => {
      const q = search.toLowerCase()
      const displayTitle = displayActivityTitle(act, '')
      const matchSearch =
        !q || displayTitle.toLowerCase().includes(q) || (act.description ?? '').toLowerCase().includes(q)
      const matchSport = !sportFilter || act.sport_type === sportFilter
      return matchSearch && matchSport
    })
  }, [activities, search, sportFilter])

  // Keep selected items at the top.
  const sortedFiltered = useMemo(() => {
    return [...filtered].sort((a, b) => {
      const aSelected = selectedIds.has(a.id) ? 0 : 1
      const bSelected = selectedIds.has(b.id) ? 0 : 1
      return aSelected - bSelected
    })
  }, [filtered, selectedIds])

  // Unique sport types for dropdown
  const sportTypes = useMemo(() => {
    const types = new Set(activities.map(a => a.sport_type).filter(Boolean))
    return Array.from(types).sort()
  }, [activities])

  function toggleActivity(id: string) {
    setSelectedIds(prev => {
      const next = new Set(prev)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  }

  function toggleAll() {
    if (selectedIds.size === filtered.length) {
      setSelectedIds(new Set())
    } else {
      setSelectedIds(new Set(filtered.map(a => a.id)))
    }
  }

  return {
    isLoading,
    rows: sortedFiltered,
    sportTypes,
    search,
    setSearch,
    sportFilter,
    setSportFilter,
    selectedIds,
    toggleActivity,
    toggleAll,
    clearSelection: () => setSelectedIds(new Set()),
  }
}
