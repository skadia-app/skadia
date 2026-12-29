import { describe, expect, it } from 'vitest'
import type { RouteSegment, RouteWaypoint } from '@/api/routes'
import { cumulativeDistancesM } from '@/lib/geoUtils'
import { makeFakeRoute } from '@/test-utils/routeFixtures'
import {
  findOriginalVertexAt,
  originalReplacementDecision,
  originalsPreserved,
  stripRemovedOriginals,
} from '../routePlanner/gpxOriginal'
import { plannerGpxSaveError, routePayload } from '../routePlanner/routePayload'
import { INITIAL_STATE } from '../routePlanner/state'
import { joinLegs, splitAtWaypoints } from '../routePlanner/waypointLegs'

function makeOriginalSegment(
  from: string,
  to: string,
  coords: [number, number][],
  elevations: (number | null)[],
): RouteSegment {
  const dist = cumulativeDistancesM(coords)
  return {
    from_waypoint: from,
    to_waypoint: to,
    mode: 'routed',
    gpx_original: true,
    geometry: { type: 'LineString', coordinates: coords },
    control_points: [],
    smooth: false,
    distance_m: dist.at(-1)!,
    elevation_gain: 0,
    elevation_loss: 0,
    elevation_profile: dist.map((dist_m, i) => ({ dist_m, ele_m: elevations[i] })),
  }
}

describe('gpxOriginal helpers and PATCH payload contract', () => {
  const coords: [number, number][] = [
    [11, 47],
    [11.000002, 47], // ~0.15 m apart
    [11.001, 47],
    [11.002, 47],
  ]
  const elevations: (number | null)[] = [500, null, 520, 0]
  const baseSeg = makeOriginalSegment('a', 'd', coords, elevations)
  const wps: RouteWaypoint[] = [
    { id: 'a', type: 'start', latlng: [47, 11] },
    { id: 'd', type: 'end', latlng: [47, 11.002] },
  ]

  it('recognizes exact split and rejoin as preserved, and reports exact partial or full replacements', () => {
    const splitWps: RouteWaypoint[] = [wps[0], { id: 'b', type: 'via', latlng: [47, 11.000002] }, wps[1]]
    const split = splitAtWaypoints(baseSeg, splitWps, [1])
    expect(originalsPreserved([baseSeg], split)).toBe('preserved')
    expect(originalReplacementDecision([baseSeg], split)).toEqual({
      status: 'preserved',
      needsConfirmation: false,
      highlightLines: [],
      affectedCount: 0,
      wholeRoute: false,
    })
    expect(originalsPreserved(split, [joinLegs(split[0], split[1])!])).toBe('preserved')

    // Split A–B–C at B, replace only B–C: highlight only B–C and never report wholeRoute.
    const replacedSecond: RouteSegment = { ...split[1], gpx_original: undefined }
    expect(originalsPreserved([baseSeg], [split[0], replacedSecond])).toBe('replaced')
    expect(originalReplacementDecision([baseSeg], [split[0], replacedSecond])).toEqual({
      status: 'replaced',
      needsConfirmation: true,
      highlightLines: [coords.slice(1)],
      affectedCount: 1,
      wholeRoute: false,
    })

    // Split A–B–C at B, replace only A–B: highlight only A–B and keep wholeRoute false.
    const replacedFirst: RouteSegment = { ...split[0], gpx_original: undefined }
    expect(originalsPreserved([baseSeg], [replacedFirst, split[1]])).toBe('replaced')
    expect(originalReplacementDecision([baseSeg], [replacedFirst, split[1]])).toEqual({
      status: 'replaced',
      needsConfirmation: true,
      highlightLines: [coords.slice(0, 2)],
      affectedCount: 1,
      wholeRoute: false,
    })

    // Replacing both parts of A–B–C reports the full line and wholeRoute: true.
    expect(originalReplacementDecision([baseSeg], [replacedFirst, replacedSecond])).toEqual({
      status: 'replaced',
      needsConfirmation: true,
      highlightLines: [coords],
      affectedCount: 1,
      wholeRoute: true,
    })

    // Forged or unbacked original claims are rejected as invalid without opening confirmation.
    const forgedHeight = makeOriginalSegment('a', 'd', coords, [500, 999, 520, 0])
    expect(originalsPreserved([baseSeg], [forgedHeight])).toBe('invalid')
    expect(originalReplacementDecision([baseSeg], [forgedHeight])).toEqual({
      status: 'invalid',
      needsConfirmation: false,
      highlightLines: [],
      affectedCount: 0,
      wholeRoute: false,
    })
    expect(originalsPreserved([], [baseSeg])).toBe('invalid')
  })

  it('tracks multiple disjoint partial replacements, calculated separators, and rejoined consecutive originals', () => {
    const splitTwoWps: RouteWaypoint[] = [
      wps[0],
      { id: 'b', type: 'via', latlng: [47, 11.000002] },
      { id: 'c', type: 'via', latlng: [47, 11.001] },
      wps[1],
    ]
    const [ab, bc, cd] = splitAtWaypoints(baseSeg, splitTwoWps, [1, 2])

    // Middle only replaced -> 1 stretch (B–C), partial.
    expect(originalReplacementDecision([baseSeg], [ab, { ...bc, gpx_original: undefined }, cd])).toEqual({
      status: 'replaced',
      needsConfirmation: true,
      highlightLines: [coords.slice(1, 3)],
      affectedCount: 1,
      wholeRoute: false,
    })

    // Both outer stretches replaced, middle kept -> 2 disjoint stretches (A–B and C–D), partial.
    expect(
      originalReplacementDecision(
        [baseSeg],
        [{ ...ab, gpx_original: undefined }, bc, { ...cd, gpx_original: undefined }],
      ),
    ).toEqual({
      status: 'replaced',
      needsConfirmation: true,
      highlightLines: [coords.slice(0, 2), coords.slice(2, 4)],
      affectedCount: 2,
      wholeRoute: false,
    })

    // Saved route already has a calculated gap between A–B and C–D: replacing both reports 2 stretches and wholeRoute: true.
    const savedWithGap = [ab, { ...bc, gpx_original: undefined }, cd]
    expect(
      originalReplacementDecision(savedWithGap, [
        { ...ab, gpx_original: undefined },
        { ...bc, gpx_original: undefined },
        { ...cd, gpx_original: undefined },
      ]),
    ).toEqual({
      status: 'replaced',
      needsConfirmation: true,
      highlightLines: [coords.slice(0, 2), coords.slice(2, 4)],
      affectedCount: 2,
      wholeRoute: true,
    })

    // Saved consecutive originals [A–M–B, B–C] rejoined and re-split at M, replacing M–B–C -> 1 continuous highlight without duplicate B.
    const [segAC, segCD] = splitAtWaypoints(
      baseSeg,
      [wps[0], { id: 'c', type: 'via', latlng: [47, 11.001] }, wps[1]],
      [2],
    )
    const rejoined = joinLegs(segAC, segCD)!
    const [segAB, segBD] = splitAtWaypoints(
      rejoined,
      [wps[0], { id: 'b', type: 'via', latlng: [47, 11.000002] }, wps[1]],
      [1],
    )
    expect(originalReplacementDecision([segAC, segCD], [segAB, { ...segBD, gpx_original: undefined }])).toEqual({
      status: 'replaced',
      needsConfirmation: true,
      highlightLines: [coords.slice(1)],
      affectedCount: 1,
      wholeRoute: false,
    })
  })

  it('strips removed original flags from split and unsplit history segments without re-inventing protection', () => {
    const splitWps: RouteWaypoint[] = [wps[0], { id: 'b', type: 'via', latlng: [47, 11.001] }, wps[1]]
    const [first, second] = splitAtWaypoints(baseSeg, splitWps, [2])
    const saved = [first, { ...second, gpx_original: undefined }]

    // Split history state keeps A–B protected and drops protection only from removed B–C.
    const strippedSplit = stripRemovedOriginals([first, second], saved)
    expect(strippedSplit[0]).toBe(first)
    expect(strippedSplit[0].gpx_original).toBe(true)
    expect(strippedSplit[1].gpx_original).toBeUndefined()
    expect(strippedSplit[1].geometry).toEqual(second.geometry)
    expect(strippedSplit[1].elevation_profile).toEqual(second.elevation_profile)
    expect(originalsPreserved(saved, strippedSplit)).toBe('preserved')

    // Unsplit contiguous history segment A–B–C cannot keep gpx_original without re-inventing B–C protection.
    const strippedUnsplit = stripRemovedOriginals([baseSeg], saved)
    expect(strippedUnsplit).toHaveLength(1)
    expect(strippedUnsplit[0].gpx_original).toBeUndefined()
    expect(strippedUnsplit[0].geometry).toEqual(baseSeg.geometry)
    expect(strippedUnsplit[0].elevation_profile).toEqual(baseSeg.elevation_profile)
    expect(originalsPreserved(saved, strippedUnsplit)).toBe('replaced')

    // No change when everything is still on server.
    expect(stripRemovedOriginals([first], saved)).toEqual([first])
  })

  it('finds exact interior vertices by canonical coordinates', () => {
    expect(findOriginalVertexAt(baseSeg, [47, 11.000002])).toBe(1)
    expect(findOriginalVertexAt(baseSeg, [47, 11])).toBeNull() // start is not interior
    expect(findOriginalVertexAt(baseSeg, [47, 11.002])).toBeNull() // end is not interior
    expect(findOriginalVertexAt(baseSeg, [47.0005, 11.0005])).toBeNull() // off-line
  })

  it('enforces gpx_edit_version and explicit replacement consent on PATCH payloads', () => {
    const loaded = makeFakeRoute({ id: 'gpx-1', waypoints: wps, segments: [baseSeg], version: 1 })
    const preservedState = { ...INITIAL_STATE, loadedRoute: loaded, waypoints: wps, segments: [baseSeg] }
    const preservedPatch = routePayload(preservedState)
    expect(preservedPatch).toMatchObject({
      gpx_edit_version: 1,
      total_elevation_gain: null,
      total_elevation_loss: null,
    })
    expect(preservedPatch).not.toHaveProperty('replace_gpx_original')

    const replacedSeg: RouteSegment = { ...baseSeg, gpx_original: undefined }
    const replacedState = { ...INITIAL_STATE, loadedRoute: loaded, waypoints: wps, segments: [replacedSeg] }
    expect(plannerGpxSaveError(replacedState)).toBeNull()
    expect(routePayload(replacedState)).toBeNull()
    expect(routePayload(replacedState, { replaceOriginal: true })).toMatchObject({
      gpx_edit_version: 1,
      replace_gpx_original: true,
    })
  })

  it('blocks saving when a waypoint connection has a gap', () => {
    const loaded = makeFakeRoute({ id: 'gpx-gap', waypoints: wps, segments: [baseSeg], version: 1 })
    const disconnected: RouteSegment = {
      ...baseSeg,
      gpx_original: undefined,
      geometry: {
        type: 'LineString',
        coordinates: [
          [11.0005, 47],
          [11.002, 47],
        ],
      },
    }
    const state = { ...INITIAL_STATE, loadedRoute: loaded, waypoints: wps, segments: [disconnected] }
    expect(plannerGpxSaveError(state)).toBe('line')
    expect(routePayload(state, { replaceOriginal: true })).toBeNull()
  })
})
