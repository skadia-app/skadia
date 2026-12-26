import {
  DEFAULT_SEGMENT_FILTERS,
  type SegmentColorConfig,
  type SegmentsOverlayFilters,
} from '@/components/map/SegmentsOverlay'
import { useState, useCallback } from 'react'
import type { MapFilterState } from '@/lib/mapFilterState'
import { loadHeatmapColor } from '@/lib/mapHeatmap'
import type { MapSportColorConfig as SportColorConfig } from '@/lib/mapSportColors'

const defaultFilters: MapFilterState = {
  sportTypes: null,
  dateFrom: '',
  dateTo: '',
  opacity: 70,
  colorConfig: {
    mode: 'uniform',
    uniformColor: '#F97316',
  },
  showLocationTags: true,
  heatmapColor: '#F97316',
  tagFilters: [],
  gearFilters: [],
  countryCodes: [],
  isElectric: null,
  isCommute: null,
}

function loadColorConfig(): SportColorConfig {
  try {
    const saved = localStorage.getItem('skadia-sport-colors')
    if (saved) {
      const { mode, uniformColor } = JSON.parse(saved)
      return {
        mode: mode === 'per-type' ? mode : 'uniform',
        uniformColor: typeof uniformColor === 'string' ? uniformColor : defaultFilters.colorConfig.uniformColor,
      }
    }
  } catch {
    /* ignore */
  }
  return defaultFilters.colorConfig
}

export function useMapFilters() {
  const [filters, setFilters] = useState<MapFilterState>(() => ({
    ...defaultFilters,
    colorConfig: loadColorConfig(),
    heatmapColor: loadHeatmapColor(),
  }))

  const handleFilterChange = useCallback((next: MapFilterState) => {
    setFilters(next)
    localStorage.setItem(
      'skadia-sport-colors',
      JSON.stringify({ ...next.colorConfig, heatmapColor: next.heatmapColor }),
    )
  }, [])
  const [segmentColors, setSegmentColors] = useState<Partial<SegmentColorConfig>>(() => {
    try {
      const saved = localStorage.getItem('skadia-segment-colors')
      return saved ? JSON.parse(saved) : {}
    } catch {
      return {}
    }
  })
  const [segmentFilters, setSegmentFilters] = useState<SegmentsOverlayFilters>(DEFAULT_SEGMENT_FILTERS)
  const [filterPanelVisible, setFilterPanelVisible] = useState(() => {
    try {
      const saved = localStorage.getItem('skadia-filter-panel-visible')
      return saved !== null ? saved === 'true' : true
    } catch {
      return true
    }
  })

  function toggleFilters() {
    const next = !filterPanelVisible
    setFilterPanelVisible(next)
    try {
      localStorage.setItem('skadia-filter-panel-visible', String(next))
    } catch {
      /* ignore */
    }
  }
  return {
    filters,
    handleFilterChange,
    segmentFilters,
    setSegmentFilters,
    segmentColors,
    setSegmentColors,
    filterPanelVisible,
    toggleFilters,
  }
}
