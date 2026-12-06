import { beforeEach, describe, expect, it } from 'vitest'
import {
  FALLBACK_DEFAULT_BASE_STYLE,
  MAP_DEFAULTS_STORAGE_KEY,
  loadDefaultBaseStyle,
  saveDefaultBaseStyle,
} from '@/lib/mapDefaults'

describe('mapDefaults', () => {
  beforeEach(() => {
    localStorage.clear()
  })

  it('returns fallback osm when storage is empty or malformed', () => {
    expect(loadDefaultBaseStyle()).toBe(FALLBACK_DEFAULT_BASE_STYLE)
    localStorage.setItem(MAP_DEFAULTS_STORAGE_KEY, '{not-json')
    expect(loadDefaultBaseStyle()).toBe(FALLBACK_DEFAULT_BASE_STYLE)
    localStorage.setItem(MAP_DEFAULTS_STORAGE_KEY, JSON.stringify({ baseStyle: 'topo' }))
    expect(loadDefaultBaseStyle()).toBe(FALLBACK_DEFAULT_BASE_STYLE)
  })

  it('reads defaultBaseStyle written by SettingsPage', () => {
    localStorage.setItem(MAP_DEFAULTS_STORAGE_KEY, JSON.stringify({ defaultBaseStyle: 'offline' }))
    expect(loadDefaultBaseStyle()).toBe('offline')
  })

  it('persists defaultBaseStyle while preserving sibling keys', () => {
    localStorage.setItem(MAP_DEFAULTS_STORAGE_KEY, JSON.stringify({ otherSetting: 42 }))
    saveDefaultBaseStyle('topo')
    expect(JSON.parse(localStorage.getItem(MAP_DEFAULTS_STORAGE_KEY) ?? '{}')).toEqual({
      otherSetting: 42,
      defaultBaseStyle: 'topo',
    })
    expect(loadDefaultBaseStyle()).toBe('topo')
  })

  it('repairs corrupted JSON in skadia-map-defaults when saving', () => {
    localStorage.setItem(MAP_DEFAULTS_STORAGE_KEY, '{corrupt')
    saveDefaultBaseStyle('offline')
    expect(JSON.parse(localStorage.getItem(MAP_DEFAULTS_STORAGE_KEY) ?? '{}')).toEqual({
      defaultBaseStyle: 'offline',
    })
    expect(loadDefaultBaseStyle()).toBe('offline')
  })
})
