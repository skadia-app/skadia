import { act, renderHook } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import type { GeoFeature } from '@/api/geodata'
import { useAreaDialogOptions } from './useAreaDialogOptions'

const props = {
  offered: ['osm_data', 'elevation', 'offline_map'] as GeoFeature[],
  defaults: { features: ['osm_data', 'elevation'] as GeoFeature[], auto_update: true },
  allCategories: ['peaks', 'water'],
}

describe('useAreaDialogOptions', () => {
  it('does not publish another options state when the current preset is applied again', () => {
    const { result } = renderHook(() => useAreaDialogOptions(props))
    const previous = result.current
    act(() => result.current.applyPreset(result.current.presets[0]))
    expect(result.current).toBe(previous)
  })

  it('restores a preset automatic-update choice even when its features have not changed', () => {
    const { result } = renderHook(() => useAreaDialogOptions(props))
    const features = result.current.features
    act(() => result.current.setAutoUpdate(false))
    act(() => result.current.applyPreset(result.current.presets[0]))
    expect(result.current.features).toBe(features)
    expect(result.current.autoUpdate).toBe(true)
  })

  it('preserves automatic updates when applying a preset without its own choice', () => {
    const { result } = renderHook(() => useAreaDialogOptions(props))
    act(() => result.current.setAutoUpdate(false))
    act(() => result.current.applyPreset(result.current.presets[3]))
    expect(result.current.features).toEqual(['offline_map'])
    expect(result.current.autoUpdate).toBe(false)
    const previous = result.current
    act(() => result.current.applyPreset(result.current.presets[3]))
    expect(result.current).toBe(previous)
  })
})
