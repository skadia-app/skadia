import { useCallback, useEffect, useMemo, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import type { RouteSegment, RouteSuggestion, RouteWaypoint } from '@/api/routes'
import { alreadySelectedProfile } from '@/hooks/useRoutingProfileDefaults'
import type { RoutingEngine, SegmentKey, useRoutePlanner } from '@/hooks/useRoutePlanner'
import { adjacentOriginals, findOriginalVertexAt, originalReplacementDecision } from '@/hooks/routePlanner/gpxOriginal'
import { legKey, legKeys } from '@/hooks/routePlanner/legWork'
import { isGpxOriginal, segmentCoordinates, segmentLengthM } from '@/hooks/routePlanner/routeAxis'
import { segmentKey } from '@/hooks/routePlanner/stats'
import { joinLegs } from '@/hooks/routePlanner/waypointLegs'
import { gpxPosition, samePlace } from '@/lib/gpx/lines'
import type { ProfileConfig } from '@/lib/routingProfiles'

export type OriginalPrompt =
  | {
      kind: 'edit'
      action: 'replace' | 'remove'
      editSession: symbol
      revision: number
      affectedCount: number
      affectedDistanceM: number
      wholeRoute: boolean
      highlightLines: GeoJSON.Position[][]
      apply: () => void
    }
  | {
      kind: 'save'
      beforeSwitch?: boolean
      editSession: symbol
      revision: number
      serverVersion: number | undefined
      affectedCount: number
      wholeRoute: boolean
      highlightLines: GeoJSON.Position[][]
      apply: () => void
      onCancel?: () => void
    }

function linesOf(segments: RouteSegment[]): GeoJSON.Position[][] {
  return segments.map(segmentCoordinates).filter(coords => coords.length >= 2)
}

function distanceOf(segments: RouteSegment[]): number {
  return segments.reduce((sum, seg) => sum + segmentLengthM(seg), 0)
}

/**
 * Guards every planner action that would replace or remove protected original
 * GPX sections, highlights the affected lines on the map, and binds every
 * confirmation strictly to the current edit session, revision and server version.
 */
export function useOriginalProtection(planner: ReturnType<typeof useRoutePlanner>, paused: boolean) {
  const queryClient = useQueryClient()
  const [prompt, setPrompt] = useState<OriginalPrompt | null>(null)
  const saveReplacement = useMemo(() => {
    const loaded = planner.loadedRoute
    if (!loaded?.segments.some(isGpxOriginal)) return null
    const decision = originalReplacementDecision(loaded.segments, planner.segments)
    return decision.needsConfirmation ? decision : null
  }, [planner.loadedRoute, planner.segments])

  // Cancel, pause, undo/redo, route reload or a newer server version invalidate any open confirmation.
  useEffect(() => {
    if (!prompt) return
    const pauseBlocks = paused && !(prompt.kind === 'save' && prompt.beforeSwitch)
    const staleEdit = pauseBlocks || planner.editSession !== prompt.editSession || planner.revision !== prompt.revision
    const staleSave =
      prompt.kind === 'save' &&
      (planner.loadedRoute?.version !== prompt.serverVersion || !planner.canSave || !saveReplacement)
    if (staleEdit || staleSave) {
      if (prompt.kind === 'save') prompt.onCancel?.()
      setPrompt(null)
    }
  }, [
    prompt,
    paused,
    planner.editSession,
    planner.revision,
    planner.loadedRoute?.version,
    planner.canSave,
    saveReplacement,
  ])

  const askEdit = useCallback(
    (action: 'replace' | 'remove', affected: RouteSegment[], apply: () => void) => {
      setPrompt({
        kind: 'edit',
        action,
        editSession: planner.editSession,
        revision: planner.revision,
        affectedCount: affected.length,
        affectedDistanceM: distanceOf(affected),
        wholeRoute: affected.length >= planner.segments.length && planner.segments.length > 0,
        highlightLines: linesOf(affected),
        apply,
      })
    },
    [planner.editSession, planner.revision, planner.segments.length],
  )

  const moveWaypoint = useCallback(
    (wpId: string, latlng: [number, number]) => {
      const idx = planner.waypoints.findIndex(w => w.id === wpId)
      if (idx < 0) return
      const current = planner.waypoints[idx].latlng
      const fromPos = gpxPosition(current[1], current[0])
      const toPos = gpxPosition(latlng[1], latlng[0])
      if (typeof fromPos !== 'string' && typeof toPos !== 'string' && samePlace(fromPos, toPos)) return

      const affected = adjacentOriginals(planner.segments, wpId)
      if (!affected.length) {
        planner.moveWaypoint(wpId, latlng)
        return
      }
      askEdit('replace', affected, () => planner.moveWaypoint(wpId, latlng, { replaceOriginals: true }))
    },
    [planner, askEdit],
  )

  const removeWaypoint = useCallback(
    (wpId: string) => {
      const idx = planner.waypoints.findIndex(w => w.id === wpId)
      if (idx < 0) return
      const into = planner.segments.find(seg => seg.to_waypoint === wpId)
      const from = planner.segments.find(seg => seg.from_waypoint === wpId)
      // Removing a split waypoint between two adjacent original legs rejoins them cleanly without confirmation.
      if (into && from && isGpxOriginal(into) && isGpxOriginal(from) && joinLegs(into, from)) {
        planner.removeWaypoint(wpId)
        return
      }
      const affected = adjacentOriginals(planner.segments, wpId)
      if (!affected.length) {
        planner.removeWaypoint(wpId)
        return
      }
      const action = idx > 0 && idx < planner.waypoints.length - 1 ? 'replace' : 'remove'
      askEdit(action, affected, () => planner.removeWaypoint(wpId, { replaceOriginals: true }))
    },
    [planner, askEdit],
  )

  const insertViaWaypoint = useCallback(
    (afterId: string, latlng: [number, number], options?: { vertexIndex?: number }) => {
      const idx = planner.waypoints.findIndex(w => w.id === afterId)
      const [before, after] = [planner.waypoints[idx], planner.waypoints[idx + 1]]
      if (!before || !after) return
      const key = legKey(before, after)
      const leg = planner.segments.find(seg => segmentKey(seg) === key)
      if (leg && isGpxOriginal(leg)) {
        const cutIndex = findOriginalVertexAt(leg, latlng, options?.vertexIndex)
        if (cutIndex !== null) {
          planner.insertViaWaypoint(afterId, latlng, { vertexIndex: cutIndex })
          return
        }
        askEdit('replace', [leg], () => planner.insertViaWaypoint(afterId, latlng, { replaceOriginals: true }))
        return
      }
      planner.insertViaWaypoint(afterId, latlng)
    },
    [planner, askEdit],
  )

  const reorderWaypoints = useCallback(
    (waypoints: RouteWaypoint[]) => {
      if (waypoints.every((wp, i) => wp.id === planner.waypoints[i]?.id)) return
      const kept = new Set(legKeys(waypoints))
      const affected = planner.segments.filter(seg => isGpxOriginal(seg) && !kept.has(segmentKey(seg)))
      if (!affected.length) {
        planner.reorderWaypoints(waypoints)
        return
      }
      askEdit('replace', affected, () => planner.reorderWaypoints(waypoints, { replaceOriginals: true }))
    },
    [planner, askEdit],
  )

  const makeSegmentOffroad = useCallback(
    (key: SegmentKey) => {
      const seg = planner.segments.find(s => s.from_waypoint === key.from && s.to_waypoint === key.to)
      if (!seg || !isGpxOriginal(seg)) {
        planner.makeSegmentOffroad(key)
        return
      }
      askEdit('replace', [seg], () => planner.makeSegmentOffroad(key, { replaceOriginals: true }))
    },
    [planner, askEdit],
  )

  const setProfileAndRecalculate = useCallback(
    (config: ProfileConfig) => {
      const current = planner.profile.config
      if (alreadySelectedProfile(queryClient, current, config, planner.use.profile === '')) return
      const affected = planner.segments.filter(isGpxOriginal)
      if (!affected.length) {
        planner.profile.setAndRecalculate(config)
        return
      }
      askEdit('replace', affected, () => planner.profile.setAndRecalculate(config, { replaceOriginals: true }))
    },
    [planner, queryClient, askEdit],
  )

  const setBrouterProfile = useCallback(
    (profile: string) => {
      if (planner.use.profile && planner.brouterProfile === profile) return
      const wouldRecalc = planner.routingEngine === 'brouter' && planner.waypoints.length >= 2
      const affected = wouldRecalc ? planner.segments.filter(isGpxOriginal) : []
      if (!affected.length) {
        planner.setBrouterProfile(profile)
        return
      }
      askEdit('replace', affected, () => planner.setBrouterProfile(profile, { replaceOriginals: true }))
    },
    [planner, askEdit],
  )

  const setRoutingEngine = useCallback(
    (engine: RoutingEngine) => {
      if (planner.routingEngine === engine) return
      const affected = planner.wouldRecalculateEngine(engine) ? planner.segments.filter(isGpxOriginal) : []
      if (!affected.length) {
        planner.setRoutingEngine(engine)
        return
      }
      askEdit('replace', affected, () => planner.setRoutingEngine(engine, { replaceOriginals: true }))
    },
    [planner, askEdit],
  )

  const clear = useCallback(() => {
    const affected = planner.segments.filter(isGpxOriginal)
    if (!affected.length) {
      planner.clear()
      return
    }
    askEdit('remove', affected, () => planner.clear({ replaceOriginals: true }))
  }, [planner, askEdit])

  const loadSuggestion = useCallback(
    (suggestion: RouteSuggestion, onAccepted?: () => void) => {
      const affected = planner.segments.filter(isGpxOriginal)
      if (!affected.length) {
        planner.loadSuggestion(suggestion)
        onAccepted?.()
        return
      }
      askEdit('replace', affected, () => {
        planner.loadSuggestion(suggestion, { replaceOriginals: true })
        onAccepted?.()
      })
    },
    [planner, askEdit],
  )

  const openSaveConfirmation = useCallback(
    ({
      beforeSwitch,
      apply,
      onCancel,
    }: {
      beforeSwitch?: boolean
      apply: (confirmed: { revision: number; serverVersion: number | undefined }) => void
      onCancel?: () => void
    }): boolean => {
      const loaded = planner.loadedRoute
      if (!loaded || !saveReplacement) return false
      const confirmedRevision = planner.revision
      const confirmedServerVersion = loaded.version
      setPrompt({
        kind: 'save',
        beforeSwitch,
        editSession: planner.editSession,
        revision: confirmedRevision,
        serverVersion: confirmedServerVersion,
        affectedCount: saveReplacement.affectedCount,
        wholeRoute: saveReplacement.wholeRoute,
        highlightLines: saveReplacement.highlightLines,
        apply: () => apply({ revision: confirmedRevision, serverVersion: confirmedServerVersion }),
        onCancel,
      })
      return true
    },
    [planner.editSession, planner.loadedRoute, planner.revision, saveReplacement],
  )

  const saveExistingRoute = useCallback(() => {
    if (!planner.canSave) return
    const opened = openSaveConfirmation({
      apply: ({ revision, serverVersion }) =>
        planner.profile.saveRoute(
          {},
          {
            replaceOriginal: true,
            expectedRevision: revision,
            expectedServerVersion: serverVersion,
          },
        ),
    })
    if (!opened) planner.profile.saveRoute()
  }, [planner.canSave, planner.profile.saveRoute, openSaveConfirmation])

  const confirmSaveForSwitch = useCallback((): Promise<boolean> => {
    if (!planner.canSave) return Promise.resolve(false)
    if (!saveReplacement) return Promise.resolve(true)
    return new Promise<boolean>(resolve => {
      let settled = false
      const settle = (value: boolean) => {
        if (settled) return
        settled = true
        resolve(value)
      }
      if (
        !openSaveConfirmation({
          beforeSwitch: true,
          apply: () => settle(true),
          onCancel: () => settle(false),
        })
      ) {
        settle(true)
      }
    })
  }, [planner.canSave, saveReplacement, openSaveConfirmation])

  const cancel = useCallback(() => {
    if (prompt?.kind === 'save') prompt.onCancel?.()
    setPrompt(null)
  }, [prompt])
  const confirm = useCallback(() => {
    if (!prompt) return
    const pauseBlocks = paused && !(prompt.kind === 'save' && prompt.beforeSwitch)
    if (pauseBlocks || planner.editSession !== prompt.editSession || planner.revision !== prompt.revision) {
      if (prompt.kind === 'save') prompt.onCancel?.()
      setPrompt(null)
      return
    }
    if (
      prompt.kind === 'save' &&
      (planner.loadedRoute?.version !== prompt.serverVersion || !planner.canSave || !saveReplacement)
    ) {
      prompt.onCancel?.()
      setPrompt(null)
      return
    }
    const run = prompt.apply
    setPrompt(null)
    run()
  }, [
    prompt,
    paused,
    planner.editSession,
    planner.revision,
    planner.loadedRoute?.version,
    planner.canSave,
    saveReplacement,
  ])

  return {
    prompt,
    highlightLines: prompt?.highlightLines ?? null,
    confirm,
    cancel,
    confirmSaveForSwitch,
    actions: {
      moveWaypoint,
      removeWaypoint,
      insertViaWaypoint,
      reorderWaypoints,
      makeSegmentOffroad,
      setProfileAndRecalculate,
      setBrouterProfile,
      setRoutingEngine,
      clear,
      loadSuggestion,
      saveExistingRoute,
    },
  }
}
