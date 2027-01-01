import { useMemo, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { fetchActivities } from '@/api/activities'
import { displayActivityTitle } from '@/lib/activityTitle'

/** Activities without GPS and without an assigned location, with the filters and the selection of their list. */
export function useUnlocatedActivities() {
  const [search, setSearch] = useState('')
  const [sportFilter, setSportFilter] = useState('')
  const [chosenIds, setChosenIds] = useState<Set<string>>(new Set())

  const {
    data: activitiesData,
    isError,
    isFetching,
    refetch,
  } = useQuery({
    queryKey: ['unlocated-activities'],
    queryFn: () => fetchActivities(undefined, 100, undefined, undefined, { hasGPS: false, hasLocation: false }),
  })
  const activities = activitiesData?.activities ?? []

  // What has left the list, for example through an assignment elsewhere, is no longer selected.
  const selectedIds = useMemo(() => {
    const listed = new Set(activities.map(a => a.id))
    return new Set([...chosenIds].filter(id => listed.has(id)))
  }, [activities, chosenIds])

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
    setChosenIds(prev => {
      const next = new Set(prev)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  }

  // "Select all" is about the rows the filters show; a hidden selection stays as it is.
  const selectedRows = filtered.filter(a => selectedIds.has(a.id)).length
  const allSelected = selectedRows > 0 && selectedRows === filtered.length

  function toggleAll() {
    const next = new Set(selectedIds)
    for (const { id } of filtered) {
      if (allSelected) next.delete(id)
      else next.add(id)
    }
    setChosenIds(next)
  }

  return {
    isLoaded: activitiesData !== undefined,
    isError,
    isFetching,
    retry: () => void refetch(),
    rows: sortedFiltered,
    sportTypes,
    search,
    setSearch,
    sportFilter,
    setSportFilter,
    selectedIds,
    toggleActivity,
    toggleAll,
    allSelected,
    someSelected: selectedRows > 0 && !allSelected,
    clearSelection: () => setChosenIds(new Set()),
  }
}
