import { useState, useEffect, useMemo } from 'react'
import type { Activity } from '@/api/types'
import { getSegmentGroup } from '@/lib/sportTaxonomy'
import { defaultSpeedMode } from '@/lib/sportFieldLabels'

export function useActivitySpeedMode(activity: Activity | undefined) {
  // Speed/Pace toggle — persisted per segment group
  const segGroup = activity ? getSegmentGroup(activity.sport_type) : 'generic'
  const speedStorageKey = `skadia-speed-format:${segGroup}`
  const [speedMode, setSpeedMode] = useState<'speed' | 'pace'>('speed')
  useEffect(() => {
    if (!activity) return
    const key = `skadia-speed-format:${getSegmentGroup(activity.sport_type)}`
    const stored = localStorage.getItem(key)
    if (stored === 'speed' || stored === 'pace') {
      setSpeedMode(stored)
    } else {
      setSpeedMode(defaultSpeedMode(activity.sport_type))
    }
  }, [activity?.id])
  const handleSpeedModeChange = (mode: 'speed' | 'pace') => {
    setSpeedMode(mode)
    localStorage.setItem(speedStorageKey, mode)
  }

  return { speedMode, handleSpeedModeChange }
}

export function useActivityModuleVisibility(
  activeActivityId: string,
  geoPOIAvailable: boolean,
  surfaceEnrichmentAvailable: boolean,
  osmLiftSnapAvailable: boolean,
) {
  const storageKey = `skadia-hidden-modules-${activeActivityId ?? ''}`
  const [hiddenModules, setHiddenModules] = useState(() => readHiddenModules(storageKey))
  useEffect(() => {
    setHiddenModules(readHiddenModules(storageKey))
  }, [storageKey])
  const toggleModule = (name: string) => {
    setHiddenModules(prev => {
      const next = new Set(prev)
      if (next.has(name)) next.delete(name)
      else next.add(name)
      try {
        localStorage.setItem(storageKey, JSON.stringify([...next]))
      } catch {
        /* ignore */
      }
      return next
    })
  }

  const effectiveHiddenModules = useMemo(() => {
    const next = new Set(hiddenModules)
    if (!geoPOIAvailable) {
      for (const name of ['summits', 'forests', 'water', 'settlements', 'borders', 'stops']) {
        next.add(name)
      }
    }
    if (!surfaceEnrichmentAvailable) {
      next.add('surfaces')
    }
    if (!osmLiftSnapAvailable) {
      next.add('lifts_osm')
    }
    return next
  }, [geoPOIAvailable, hiddenModules, osmLiftSnapAvailable, surfaceEnrichmentAvailable])

  return { hiddenModules, effectiveHiddenModules, toggleModule }
}

function readHiddenModules(key: string): Set<string> {
  try {
    const raw = localStorage.getItem(key)
    return raw ? new Set(JSON.parse(raw) as string[]) : new Set()
  } catch {
    return new Set()
  }
}
