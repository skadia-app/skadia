import { useRef, useEffect, useState, useCallback } from 'react'
import { applyMapStyle } from '@/lib/applyMapStyle'
import type * as maplibregl from '@/lib/maplibre'
import type { BaseStyle } from '@/lib/mapStyles'
import {
  INITIAL_MAP_CENTER,
  INITIAL_MAP_ZOOM,
  loadViewport,
  createViewportWriter,
  type StoredViewport,
} from '@/lib/mapViewport'
import { loadDefaultBaseStyle } from '@/lib/mapDefaults'
import { useBaseMapStyle, type UseBaseMapStyleResult } from '@/hooks/useBaseMapStyle'
import { useTheme } from '@/lib/theme'
import { removeTerraIncognitaLayers } from '@/lib/mapTerraIncognita'
import { type ViewMode, VIEW_MODES } from '@/lib/mapFilterState'
import type { MapRef } from './mapRef'
import { removeOverlayLayers } from './activityLayers'

export function useMapViewport() {
  const { theme: uiTheme, setTheme: setUiTheme } = useTheme()
  const themeBeforeDarkMap = useRef<'light' | 'dark'>('light')
  const [saveViewport] = useState(createViewportWriter)
  const [savedViewport] = useState<StoredViewport | null>(loadViewport)

  const [baseStyle, setBaseStyle] = useState<BaseStyle>(() => savedViewport?.baseStyle ?? loadDefaultBaseStyle())
  const catalog = useBaseMapStyle({ selectedKey: baseStyle })
  const { layer: selectedBaseLayer, isFallbackActive: isOfflineFallbackActive } = catalog
  const baseStyleRef = useRef(baseStyle)
  const [viewMode, setViewMode] = useState<ViewMode>(() =>
    savedViewport && VIEW_MODES.includes(savedViewport.viewMode) ? savedViewport.viewMode : 'tracks',
  )

  const viewModeRef = useRef(viewMode)
  // Dark map → UI dark mode: switching to the 'dark' map switches the full UI
  // to dark mode; switching away restores the previous state.
  // An automatic offline fallback away from 'dark' must not flip the UI theme.
  const darkMapAppliedRef = useRef(false)
  useEffect(() => {
    baseStyleRef.current = baseStyle
    if (isOfflineFallbackActive || !selectedBaseLayer) return
    if (selectedBaseLayer.key === 'dark') {
      if (!darkMapAppliedRef.current) {
        themeBeforeDarkMap.current = uiTheme
        darkMapAppliedRef.current = true
        setUiTheme('dark')
      }
    } else if (darkMapAppliedRef.current) {
      darkMapAppliedRef.current = false
      setUiTheme(themeBeforeDarkMap.current)
    }
    // Intentionally omit uiTheme as a dependency — only base layer changes should trigger this.
  }, [baseStyle, isOfflineFallbackActive, selectedBaseLayer?.key])

  // On page exit: reset dark theme if the dark map was active.
  // The normal else branch in the effect above does not run on unmount, so use a dedicated cleanup.
  useEffect(() => {
    return () => {
      if (darkMapAppliedRef.current) {
        darkMapAppliedRef.current = false
        setUiTheme(themeBeforeDarkMap.current)
      }
    }
  }, [])
  const lastPersistedViewModeRef = useRef(viewMode)
  const lastPersistedBaseStyleRef = useRef<BaseStyle>(baseStyle)
  useEffect(() => {
    viewModeRef.current = viewMode
    if (lastPersistedViewModeRef.current === viewMode) return
    lastPersistedViewModeRef.current = viewMode
    const stored = loadViewport() ?? {
      center: INITIAL_MAP_CENTER,
      zoom: INITIAL_MAP_ZOOM,
      viewMode: viewModeRef.current,
      baseStyle: baseStyleRef.current,
    }
    saveViewport({ ...stored, viewMode })
  }, [viewMode])
  // Persist explicit user baseStyle selections only (never session fallbacks).
  useEffect(() => {
    if (lastPersistedBaseStyleRef.current === baseStyle) return
    lastPersistedBaseStyleRef.current = baseStyle
    const stored = loadViewport() ?? {
      center: INITIAL_MAP_CENTER,
      zoom: INITIAL_MAP_ZOOM,
      viewMode: viewModeRef.current,
      baseStyle: baseStyleRef.current,
    }
    saveViewport({ ...stored, baseStyle })
  }, [baseStyle])
  const getViewportSnapshot = useCallback(
    () => ({
      center: savedViewport ? savedViewport.center : INITIAL_MAP_CENTER,
      zoom: savedViewport ? savedViewport.zoom : INITIAL_MAP_ZOOM,
      viewMode: viewModeRef.current,
      baseStyle: baseStyleRef.current,
    }),
    [savedViewport],
  )
  return { catalog, baseStyle, setBaseStyle, viewMode, setViewMode, getViewportSnapshot, savedViewport }
}

// Register the style switch after the planner and overlay hooks have initialized.
export function useMapStyle(
  mapRef: MapRef,
  { style: resolvedBaseStyle, styleKey: resolvedStyleKey }: UseBaseMapStyleResult,
  onStyleReady: () => void,
) {
  const appliedStyleKeyRef = useRef<string | null>(resolvedStyleKey)
  // Save camera state before setStyle() → persistent style.load handler restores it.
  const pendingCameraRestoreRef = useRef<{ center: maplibregl.LngLat; zoom: number } | null>(null)
  // The normal map mounts again after comparing, with the current resolved style.
  const initialMapStyle = resolvedBaseStyle ?? { version: 8 as const, sources: {}, layers: [] }
  function markStyleApplied() {
    pendingCameraRestoreRef.current = null
    appliedStyleKeyRef.current = resolvedStyleKey
  }
  const handleMapStyleLoad = useCallback(
    (map: maplibregl.Map) => {
      // Restore camera position atomically after style changes (prevents the race condition
      // where map.once('style.load') is registered too late for synchronous setStyle()).
      if (pendingCameraRestoreRef.current) {
        map.jumpTo(pendingCameraRestoreRef.current)
        pendingCameraRestoreRef.current = null
      }
      map.resize()
      // Cleanup only — layers are built exclusively by the useEffect (styleVersion dep).
      // Prevents duplicate addSource→removeSource→addSource, which caused canceled
      // tile requests and gaps during client-side navigation.
      removeOverlayLayers(map)
      removeTerraIncognitaLayers(map)
      onStyleReady()
    },
    [onStyleReady],
  )

  // Apply / switch map style whenever the resolved styleKey changes
  // Waits until both map layers and capabilities have loaded (resolvedStyleKey
  // is null while loading) so cold loads never get stuck on an interim base.
  useEffect(() => {
    const map = mapRef.current
    if (!map) return
    const hadAppliedStyle = appliedStyleKeyRef.current !== null
    applyMapStyle(map, resolvedBaseStyle, resolvedStyleKey, appliedStyleKeyRef, () => {
      if (hadAppliedStyle) {
        // Save camera before setStyle() — persistent style.load handler restores it.
        pendingCameraRestoreRef.current = { center: map.getCenter(), zoom: map.getZoom() }
      }
    })
  }, [resolvedBaseStyle, resolvedStyleKey])
  // During a switch the next style load still restores the old camera.
  return {
    initialMapStyle,
    markStyleApplied,
    handleMapStyleLoad,
    awaitingCamera: () => pendingCameraRestoreRef.current !== null,
  }
}
