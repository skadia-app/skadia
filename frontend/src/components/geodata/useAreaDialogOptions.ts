import { useMemo, useState } from 'react'
import {
  GEO_OFFLINE_DETAIL_DEFAULT,
  sortFeatures,
  withRequirements,
  type GeoDefaults,
  type GeoFeature,
} from '@/api/geodata'
import type { AreaDialogProps, PresetKey } from './AreaDialog'
import { sameSet } from './areaDialogHelpers'

interface Preset {
  key: PresetKey
  features: GeoFeature[]
  autoUpdate?: boolean
}

function presetsFor(offered: GeoFeature[], defaults: GeoDefaults | undefined): Preset[] {
  const mode = defaults?.brouter_mode
  const restrict = (fs: GeoFeature[]) => sortFeatures(fs.filter(f => offered.includes(f)))
  const standard = restrict(withRequirements(defaults?.features ?? offered, mode))
  return [
    {
      key: 'all',
      // A standard without any offered feature falls back to everything offered.
      features: standard.length > 0 ? standard : sortFeatures(offered),
      autoUpdate: defaults?.auto_update ?? true,
    },
    { key: 'analysis', features: restrict(['osm_data', 'elevation']), autoUpdate: false },
    // In build mode the routing segments need the map data they are built from.
    { key: 'routing', features: restrict(withRequirements(['routing_brouter'], mode)) },
    { key: 'offlineOnly', features: restrict(['offline_map']) },
  ]
}

type OptionsProps = Pick<
  AreaDialogProps,
  'area' | 'offered' | 'defaults' | 'allCategories' | 'request' | 'initialPreset' | 'initialFeatures'
>

function initialFeaturesFor(
  { area, request, offered, defaults, initialFeatures }: OptionsProps,
  presets: Preset[],
  startPreset: Preset | undefined,
): GeoFeature[] {
  const brouterMode = defaults?.brouter_mode
  if (!area && request) {
    // The functions asked for (with what they require); the standard when none of them is offered.
    const asked = withRequirements(request.features, brouterMode).filter(f => offered.includes(f))
    return asked.length > 0 ? asked : presets[0].features
  }
  if (area && request) {
    // The area's functions plus the offered ones the request asks for.
    const asked = request.features.filter(f => offered.includes(f))
    return withRequirements([...area.features, ...asked], brouterMode)
  }
  if (!area) {
    const start = (startPreset ?? presets[0]).features
    const extra = (initialFeatures ?? []).filter(f => offered.includes(f))
    if (extra.length === 0) return start
    return withRequirements([...start, ...extra], brouterMode).filter(f => offered.includes(f))
  }
  if (!startPreset) return sortFeatures(area.features)
  return withRequirements([...area.features, ...startPreset.features], brouterMode)
}

function initialAutoUpdate(area: OptionsProps['area'], presets: Preset[], startPreset: Preset | undefined): boolean {
  if (!area) return (startPreset ?? presets[0]).autoUpdate ?? true
  // Automatic updates only refresh map data: an area that gains map data
  // takes the preset's choice, one that had map data keeps its own.
  if (startPreset?.autoUpdate !== undefined && !area.features.includes('osm_data')) return startPreset.autoUpdate
  return area.auto_update
}

/** Feature choices persist across hidden sections and change together when applying a preset. */
export function useAreaDialogOptions(props: OptionsProps) {
  const { area, offered, defaults, allCategories, initialPreset } = props
  const presets = useMemo(() => presetsFor(offered, defaults), [offered, defaults])
  const brouterMode = defaults?.brouter_mode
  const initialCategories = area && area.categories.length > 0 ? area.categories : null
  const [options, setOptions] = useState(() => {
    const startPreset = presets.find(p => p.key === initialPreset && p.features.length > 0)
    return {
      features: initialFeaturesFor(props, presets, startPreset),
      autoUpdate: initialAutoUpdate(area, presets, startPreset),
      explicitCategories: initialCategories,
      offlineDetail: area?.offline_detail ?? GEO_OFFLINE_DETAIL_DEFAULT,
    }
  })
  const [showCategories, setShowCategories] = useState(initialCategories !== null)
  const { features, autoUpdate, explicitCategories, offlineDetail } = options
  const allSelected = explicitCategories === null || sameSet(explicitCategories, allCategories)
  const categoriesValue = allSelected ? [] : (explicitCategories ?? [])

  function applyPreset(p: Preset) {
    setOptions(prev => {
      const autoUpdate = p.autoUpdate ?? prev.autoUpdate
      if (prev.features === p.features && prev.autoUpdate === autoUpdate) return prev
      return { ...prev, features: p.features, autoUpdate }
    })
  }
  function toggleFeature(f: GeoFeature, checked: boolean) {
    setOptions(prev => ({
      ...prev,
      features: checked ? withRequirements([...prev.features, f], brouterMode) : prev.features.filter(x => x !== f),
    }))
  }
  function toggleCategory(id: string, checked: boolean) {
    setOptions(prev => {
      const base = prev.explicitCategories ?? [...allCategories]
      const next = checked ? [...base, id] : base.filter(c => c !== id)
      return { ...prev, explicitCategories: allCategories.filter(c => next.includes(c)) }
    })
  }
  return {
    features,
    autoUpdate,
    explicitCategories,
    offlineDetail,
    showCategories,
    allSelected,
    categoriesValue,
    hasOSM: features.includes('osm_data'),
    hasOffline: features.includes('offline_map'),
    listedFeatures: sortFeatures([...offered, ...(area?.features ?? [])]),
    presets,
    brouterMode,
    applyPreset,
    toggleFeature,
    toggleCategory,
    setAutoUpdate: (value: boolean) => setOptions(prev => ({ ...prev, autoUpdate: value })),
    setOfflineDetail: (value: number) => setOptions(prev => ({ ...prev, offlineDetail: value })),
    setExplicitCategories: (value: string[] | null) => setOptions(prev => ({ ...prev, explicitCategories: value })),
    toggleCategories: () => setShowCategories(prev => !prev),
  }
}

export type AreaDialogOptions = ReturnType<typeof useAreaDialogOptions>
