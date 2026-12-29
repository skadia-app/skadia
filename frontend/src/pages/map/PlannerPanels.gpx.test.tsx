import { act, fireEvent, screen, waitFor, within } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { getCachedETag } from '@/api/client'
import { cumulativeDistancesM } from '@/lib/geoUtils'
import { warnsBeforeUnload } from '@/test-utils/warnsBeforeUnload'
import {
  makePlannedRoute,
  openSaveDialog,
  pressSaveInDialog,
  removeWaypoint,
  renderPlanner,
  saveButton,
  untilSavable,
} from './planner.test-support'

afterEach(() => vi.unstubAllGlobals())

function makeSavedGpxRoute(
  coords: [number, number][] = [
    [11, 47],
    [11.005, 47],
    [11.01, 47],
  ],
) {
  const dist = cumulativeDistancesM(coords)
  const profile = dist.map((dist_m, i) => ({ dist_m, ele_m: i === 1 ? null : 500 + i * 10 }))
  return makePlannedRoute({
    id: 'gpx-saved',
    name: 'Hausrunde GPX',
    version: 1,
    routing_engine: null,
    waypoints: [
      { id: 'wp0', latlng: [coords[0][1], coords[0][0]], type: 'start' },
      { id: 'wp1', latlng: [coords.at(-1)![1], coords.at(-1)![0]], type: 'end' },
    ],
    segments: [
      {
        from_waypoint: 'wp0',
        to_waypoint: 'wp1',
        mode: 'routed',
        gpx_original: true,
        geometry: { type: 'LineString', coordinates: coords },
        control_points: [],
        smooth: false,
        distance_m: dist.at(-1)!,
        elevation_gain: 0,
        elevation_loss: 0,
        elevation_profile: profile,
      },
    ],
    elevation_profile: profile,
    total_distance_m: dist.at(-1)!,
    total_elevation_gain: undefined,
    total_elevation_loss: undefined,
  })
}

async function openSavedGpx(route = makeSavedGpxRoute()) {
  const rendered = await renderPlanner({ saved: [route], slow: true })
  await rendered.arrive()
  await screen.findByText(`Route: ${route.name}`)
  return rendered
}

describe('Original GPX protection in the route planner UI', () => {
  it('highlights the affected area and asks confirmation before removing/clearing; cancelling keeps the line', async () => {
    const route = makeSavedGpxRoute()
    const { page, planner } = await openSavedGpx(route)

    await act(async () => void fireEvent.click(screen.getByTitle('Route leeren')))
    expect(page().dialogs.originalProtection.highlightLines).toEqual([route.segments[0].geometry!.coordinates])
    expect(page().canPause).toBe(false)

    const dialog = within(screen.getByRole('dialog'))
    expect(dialog.getByText('Originalen GPX-Abschnitt entfernen?')).toBeInTheDocument()
    expect(dialog.getByText(/gesamte markierte originale GPX-Strecke/)).toBeInTheDocument()

    await act(async () => void fireEvent.click(dialog.getByRole('button', { name: 'Abbrechen' })))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(page().dialogs.originalProtection.highlightLines).toBeNull()
    expect(planner().segments).toHaveLength(1)
    expect(planner().segments[0].gpx_original).toBe(true)
  })

  it('confirms replacement, lets undo restore originals without sending replace_gpx_original on save', async () => {
    const route = makeSavedGpxRoute()
    const { server, page, planner } = await openSavedGpx(route)
    await untilSavable()

    // Trigger offroad replacement of the original segment.
    await act(async () => page().dialogs.originalProtection.actions.makeSegmentOffroad({ from: 'wp0', to: 'wp1' }))
    const editDialog = within(screen.getByRole('dialog'))
    expect(editDialog.getByText('Originalen GPX-Abschnitt ersetzen?')).toBeInTheDocument()
    await act(async () => void fireEvent.click(editDialog.getByRole('button', { name: 'Abschnitt ersetzen' })))

    await untilSavable()
    expect(planner().segments[0].gpx_original).toBeUndefined()
    expect(planner().needsOriginalReplacementConfirmationOnSave).toBe(true)

    // Undo restores the original segment, geometry, flag and elevation gaps.
    await act(async () => planner().undo())
    expect(planner().segments[0].gpx_original).toBe(true)
    expect(planner().needsOriginalReplacementConfirmationOnSave).toBe(false)

    // Saving now sends gpx_edit_version: 1 without replace_gpx_original and without a save confirmation dialog.
    await act(async () => void fireEvent.click(saveButton()))
    await waitFor(() => expect(server.sent('PATCH')).toHaveLength(1))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(server.sent('PATCH')[0].body).toMatchObject({ gpx_edit_version: 1 })
    expect(server.sent('PATCH')[0].body).not.toHaveProperty('replace_gpx_original')
  })

  it('requires save confirmation with copy/undo notice before patching a replaced original and strips flag on undo', async () => {
    const route = makeSavedGpxRoute()
    const { server, page, planner } = await openSavedGpx(route)
    await untilSavable()

    // Confirm replacing the original segment with offroad.
    await act(async () => page().dialogs.originalProtection.actions.makeSegmentOffroad({ from: 'wp0', to: 'wp1' }))
    await act(
      async () =>
        void fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Abschnitt ersetzen' })),
    )
    await untilSavable()

    // Clicking Update opens the save confirmation dialog with the GPX copy / undo notice.
    await act(async () => void fireEvent.click(saveButton()))
    const saveDialog = within(screen.getByRole('dialog'))
    expect(saveDialog.getByText('Ersatz der originalen GPX-Strecke speichern?')).toBeInTheDocument()
    expect(saveDialog.getByText(/neue GPX-Kopie sichern/)).toBeInTheDocument()
    expect(page().dialogs.originalProtection.highlightLines).toEqual([route.segments[0].geometry!.coordinates])
    expect(server.sent('PATCH')).toHaveLength(0)

    // Cancel leaves the server untouched.
    await act(async () => void fireEvent.click(saveDialog.getByRole('button', { name: 'Abbrechen' })))
    expect(server.sent('PATCH')).toHaveLength(0)

    // Re-open and confirm saving the replacement.
    await act(async () => void fireEvent.click(saveButton()))
    await act(
      async () =>
        void fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Ersatz speichern' })),
    )
    await waitFor(() => expect(server.sent('PATCH')).toHaveLength(1))
    expect(server.sent('PATCH')[0]).toMatchObject({
      path: '/routes/gpx-saved',
      ifMatch: '"1"',
      body: { gpx_edit_version: 1, replace_gpx_original: true },
    })

    // Undo after saved replacement restores geometry and profile, but never re-invents gpx_original: true.
    await act(async () => planner().undo())
    expect(planner().segments[0].geometry?.coordinates).toEqual(route.segments[0].geometry!.coordinates)
    expect(planner().segments[0].elevation_profile).toEqual(route.segments[0].elevation_profile)
    expect(planner().segments[0].gpx_original).toBeUndefined()

    const saveNew = () => screen.getByRole('button', { name: 'Als neue Route speichern' })
    fireEvent.click(saveNew())
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Abbrechen' }))
    expect(planner().editingRouteId).toBe(route.id)
    expect(planner().canRedo).toBe(true)
    fireEvent.click(saveNew())
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(planner().editingRouteId).toBe('gpx-route-2'))
    expect(server.sent('PATCH')).toHaveLength(1)
    expect(server.sent('POST', '/routes/gpx')[0].body).toMatchObject({
      route: {
        segments: [
          {
            gpx_original: true,
            geometry: route.segments[0].geometry,
            elevation_profile: route.segments[0].elevation_profile,
          },
        ],
      },
    })
  })

  it('invalidates an open replacement confirmation on pause or revision change', async () => {
    const route = makeSavedGpxRoute()
    const { page, pause } = await openSavedGpx(route)

    await act(async () => page().dialogs.originalProtection.actions.clear())
    expect(screen.getByRole('dialog')).toBeInTheDocument()

    await pause(true)
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(page().dialogs.originalProtection.highlightLines).toBeNull()
  })

  it('splits at an existing vertex and rejoins on removal without opening any confirmation dialog', async () => {
    const route = makeSavedGpxRoute()
    const { page, planner } = await openSavedGpx(route)

    await act(async () =>
      page().dialogs.originalProtection.actions.insertViaWaypoint('wp0', [47, 11.005], { vertexIndex: 1 }),
    )
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(planner().segments).toHaveLength(2)
    expect(planner().segments.every(s => s.gpx_original)).toBe(true)

    const midId = planner().waypoints[1].id
    await act(async () => page().dialogs.originalProtection.actions.removeWaypoint(midId))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(planner().segments).toHaveLength(1)
    expect(planner().segments[0].gpx_original).toBe(true)
  })
})

function makeUnsavedGpxDraft(name = 'Gipfeltour GPX') {
  const coords: [number, number][] = [
    [11, 47],
    [11.005, 47.002],
    [11.01, 47],
  ]
  const dist = cumulativeDistancesM(coords)
  const profile = dist.map(dist_m => ({ dist_m, ele_m: null }))
  return makePlannedRoute({
    id: '',
    name,
    sport_type: 'hiking',
    sub_type: null,
    is_electric: false,
    profile: 'hiking',
    routing_engine: null,
    waypoints: [
      { id: '11111111-1111-4111-8111-111111111110', latlng: [coords[0][1], coords[0][0]], type: 'start' },
      { id: '22222222-2222-4222-8222-222222222220', latlng: [coords.at(-1)![1], coords.at(-1)![0]], type: 'end' },
    ],
    segments: [
      {
        from_waypoint: '11111111-1111-4111-8111-111111111110',
        to_waypoint: '22222222-2222-4222-8222-222222222220',
        mode: 'routed',
        gpx_original: true,
        geometry: { type: 'LineString', coordinates: coords },
        control_points: [],
        smooth: false,
        distance_m: dist.at(-1)!,
        elevation_gain: 0,
        elevation_loss: 0,
        elevation_profile: profile,
      },
    ],
    elevation_profile: profile,
    total_distance_m: dist.at(-1)!,
    total_elevation_gain: undefined,
    total_elevation_loss: undefined,
  })
}

describe('GPX draft loading, atomic first save, and protected switch', () => {
  it('loads an unsaved GPX draft with fresh history, no DEM/routing, and warns on close immediately and after undo', async () => {
    const { server, page, planner } = await renderPlanner()
    const draft = makeUnsavedGpxDraft()
    let accepted = false
    const onAccepted = vi.fn()
    await act(async () => {
      accepted = page().requestGpxDraft(draft, { onAccepted })
    })
    expect(accepted).toBe(true)
    expect(onAccepted).toHaveBeenCalledOnce()
    expect(page().plannerActive).toBe(true)
    expect(planner().editingRouteId).toBeNull()
    expect(planner().draftName).toBe('Gipfeltour GPX')
    expect(planner().hasUnsavedChanges).toBe(true)
    expect(planner().canUndo).toBe(false)
    expect(warnsBeforeUnload()).toBe(true)
    expect(server.sent('POST', '/routing/route-internal')).toHaveLength(0)
    expect(server.sent('POST', '/elevation/profile')).toHaveLength(0)

    // Closing warns immediately even before any edit.
    await act(async () => void fireEvent.click(screen.getByTitle('Schließen')))
    expect(within(screen.getByRole('dialog')).getByText('Änderungen verwerfen?')).toBeInTheDocument()
    await act(
      async () =>
        void fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Weiter planen' })),
    )

    // Split losslessly and undo back to start: still unsaved and still warns on close.
    await act(async () =>
      page().dialogs.originalProtection.actions.insertViaWaypoint(
        '11111111-1111-4111-8111-111111111110',
        [47.002, 11.005],
        { vertexIndex: 1 },
      ),
    )
    expect(planner().segments).toHaveLength(2)
    await act(async () => planner().undo())
    expect(planner().segments).toHaveLength(1)
    expect(planner().canUndo).toBe(false)
    expect(planner().hasUnsavedChanges).toBe(true)
    expect(warnsBeforeUnload()).toBe(true)
  })

  it('saves a GPX draft atomically with tags via POST /routes/gpx without calling PUT /tags and binds ETag for later updates', async () => {
    const { server, page, planner } = await renderPlanner()
    await act(async () => {
      page().requestGpxDraft(makeUnsavedGpxDraft('Kammrunde'))
    })
    await openSaveDialog()
    const dialog = within(screen.getByRole('dialog'))
    expect(dialog.getByDisplayValue('Kammrunde')).toBeInTheDocument()

    // Select a tag in the metadata form.
    const tagInput = dialog.getByPlaceholderText(/Tag suchen/i)
    fireEvent.focus(tagInput)
    fireEvent.click(await dialog.findByRole('button', { name: 'Alpen' }))

    await act(async () => void fireEvent.click(dialog.getByRole('button', { name: 'Speichern' })))
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())

    expect(server.sent('POST', '/routes/gpx')).toHaveLength(1)
    expect(server.sent('POST', '/routes/gpx')[0].body).toMatchObject({
      allow_copy: false,
      tag_ids: ['11111111-1111-4111-8111-111111111111'],
      route: { name: 'Kammrunde', sport_type: 'hiking' },
    })
    expect(server.sent('POST', '/routes/gpx')[0].body.route).not.toHaveProperty('routing_engine')
    // Never calls POST /routes or PUT /routes/:id/tags!
    expect(server.sent('POST', '/routes').filter(r => r.path === '/routes')).toHaveLength(0)
    expect(server.sent('PUT')).toHaveLength(0)

    expect(planner().editingRouteId).toBe('gpx-route-1')
    expect(planner().hasUnsavedChanges).toBe(false)
    expect(getCachedETag('/routes/gpx-route-1')).toBe('"1"')

    // Subsequent update uses PATCH with If-Match: "1" and gpx_edit_version: 1.
    await act(async () => void fireEvent.click(saveButton()))
    await waitFor(() => expect(server.sent('PATCH')).toHaveLength(1))
    expect(server.sent('PATCH')[0]).toMatchObject({
      path: '/routes/gpx-route-1',
      ifMatch: '"1"',
      body: { gpx_edit_version: 1 },
    })
  })

  it('checks the actual course on first save even when every original leg was replaced', async () => {
    const { server, page, planner } = await renderPlanner()
    const draft = makeUnsavedGpxDraft('Full replacement')
    await act(async () => {
      page().requestGpxDraft(draft)
    })
    const [start, end] = draft.waypoints
    await act(async () => page().dialogs.originalProtection.actions.makeSegmentOffroad({ from: start.id, to: end.id }))
    await act(async () => void fireEvent.click(screen.getByRole('button', { name: 'Abschnitt ersetzen' })))
    await untilSavable()
    expect(planner().segments[0].gpx_original).toBeUndefined()
    await openSaveDialog()
    await act(
      async () => void fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Speichern' })),
    )
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(server.sent('POST', '/routes').map(r => r.path)).toEqual(['/routes/gpx'])
    expect(server.sent('PUT')).toHaveLength(0)
    await act(async () => planner().undo())
    expect(planner().segments[0].gpx_original).toBeUndefined()
    expect(planner().segments[0].geometry).toEqual(draft.segments[0].geometry)
  })

  it('handles duplicate, explicit copy, lost response retry (200 v1 with server tags) and 200 changed (v2 reload vs copy)', async () => {
    const { server, page, planner } = await renderPlanner()
    await act(async () => {
      page().requestGpxDraft(makeUnsavedGpxDraft('Panorama'))
    })

    // 1. 409 duplicate -> offers copy, does not bind.
    server.answerOnce('POST', '/routes/gpx', () => ({ status: 409, body: { code: 'duplicate' } }))
    await openSaveDialog()
    const dialog = () => within(screen.getByRole('dialog'))
    await act(async () => void fireEvent.click(dialog().getByRole('button', { name: 'Speichern' })))
    expect(await dialog().findByText('Strecke bereits vorhanden')).toBeInTheDocument()
    expect(planner().editingRouteId).toBeNull()
    expect(getCachedETag('/routes/gpx-route-1')).toBeUndefined()

    // 2. Click "Trotzdem als Kopie speichern", simulate lost response (503 -> uncertain).
    server.answerOnce('POST', '/routes/gpx', () => ({ status: 503, body: {} }))
    await act(async () => void fireEvent.click(dialog().getByRole('button', { name: 'Trotzdem als Kopie speichern' })))
    expect(await dialog().findByText(/Speicherstand unklar/)).toBeInTheDocument()
    const [dupReq, copyReq] = server.sent('POST', '/routes/gpx')
    expect(copyReq.body.allow_copy).toBe(true)
    expect(copyReq.body.operation_id).not.toBe(dupReq.body.operation_id)

    // Clearing is undoable. Neither the empty edit nor its redo may take over the pending copy.
    await act(async () => void fireEvent.click(dialog().getByRole('button', { name: 'Abbrechen' })))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    await act(async () => planner().clear({ replaceOriginals: true }))
    expect(planner().profile.gpxSave.lastMetadata).toBeNull()
    await act(async () => planner().undo())
    await act(async () => planner().redo())
    await act(async () => planner().undo())
    expect(planner().profile.gpxSave.lastMetadata?.name).toBe('Panorama')
    await openSaveDialog()
    expect(dialog().getByText(/Speicherstand unklar/)).toBeInTheDocument()

    // 3. Retry replays the exact copy operation_id; server returns 200 version 2 (changed elsewhere).
    const changedRoute = {
      ...makeUnsavedGpxDraft('Panorama Server'),
      id: 'srv-changed',
      version: 2,
      tags: [{ id: '22222222-2222-4222-8222-222222222222', name: 'Favorit', color: '#16a34a' }],
    }
    server.answerOnce('POST', '/routes/gpx', () => ({ status: 200, body: changedRoute }))
    await act(async () => void fireEvent.click(dialog().getByRole('button', { name: 'Erneut versuchen' })))
    expect(await dialog().findByText('Bereits angelegt und inzwischen geändert')).toBeInTheDocument()
    const retryReq = server.sent('POST', '/routes/gpx')[2]
    expect(retryReq.body.operation_id).toBe(copyReq.body.operation_id)
    expect(retryReq.body.allow_copy).toBe(true)

    // Must NOT bind route or ETag automatically and must NOT call PUT /tags!
    expect(planner().editingRouteId).toBeNull()
    expect(getCachedETag('/routes/srv-changed')).toBeUndefined()
    expect(server.sent('PUT')).toHaveLength(0)

    // Explicit "Serverstand neu laden" binds version 2 and loads the server route.
    await act(async () => void fireEvent.click(dialog().getByRole('button', { name: 'Serverstand neu laden' })))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(planner().editingRouteId).toBe('srv-changed')
    expect(planner().loadedRoute?.version).toBe(2)
    expect(planner().loadedRoute?.tags).toEqual(changedRoute.tags)
    expect(getCachedETag('/routes/srv-changed')).toBe('"2"')
  })

  it('replays a lost save that returns 200 v1 with updated server tags without calling PUT /tags', async () => {
    const { server, page, planner } = await renderPlanner()
    await act(async () => {
      page().requestGpxDraft(makeUnsavedGpxDraft('Tag-Replay'))
    })
    const replayedRoute = {
      ...makeUnsavedGpxDraft('Tag-Replay'),
      id: 'gpx-replayed',
      version: 1,
      tags: [{ id: '22222222-2222-4222-8222-222222222222', name: 'Favorit', color: '#16a34a' }],
    }
    server.answerOnce('POST', '/routes/gpx', () => ({ status: 502, body: {} }))

    await openSaveDialog()
    const dialog = () => within(screen.getByRole('dialog'))
    await act(async () => void fireEvent.click(dialog().getByRole('button', { name: 'Speichern' })))
    expect(await dialog().findByText(/Speicherstand unklar/)).toBeInTheDocument()

    server.answerOnce('POST', '/routes/gpx', () => ({ status: 200, body: replayedRoute }))
    await act(async () => void fireEvent.click(dialog().getByRole('button', { name: 'Erneut versuchen' })))
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(server.sent('PUT')).toHaveLength(0)
    expect(planner().editingRouteId).toBe('gpx-replayed')
    expect(planner().loadedRoute?.tags).toEqual(replayedRoute.tags)
    expect(getCachedETag('/routes/gpx-replayed')).toBe('"1"')
  })

  it('never binds a GPX save result if the planner switched to another edit session while saving', async () => {
    const { server, page, planner } = await renderPlanner()
    await act(async () => {
      page().requestGpxDraft(makeUnsavedGpxDraft('Alt'))
    })
    const release = server.holdOnce('POST', '/routes/gpx')
    await openSaveDialog()
    await act(
      async () => void fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Speichern' })),
    )
    await waitFor(() => expect(server.sent('POST', '/routes/gpx')).toHaveLength(1))

    // Switch to another route while the request is still in flight.
    await act(async () => planner().loadGpxDraft(makeUnsavedGpxDraft('Neu')))
    await release()

    expect(planner().editingRouteId).toBeNull()
    expect(planner().draftName).toBe('Neu')
    expect(getCachedETag('/routes/gpx-route-1')).toBeUndefined()
  })

  it('protects redoable saved state, cleared history, single waypoint and activity drafts with 3-way switch rules', async () => {
    // 1. Saved route edited then undone -> redoable: protected, Save disabled with redo-only reason.
    const saved = makePlannedRoute({ id: 'saved-1', name: 'Alte Route' })
    const { page, planner } = await renderPlanner({ saved: [saved] })
    await removeWaypoint(1)
    await act(async () => planner().undo())
    expect(planner().canRedo).toBe(true)
    expect(planner().hasUnsavedChanges).toBe(false)

    const incoming = makeUnsavedGpxDraft('Neue GPX')
    const onCancelled = vi.fn()
    await act(async () => {
      page().requestGpxDraft(incoming, { onCancelled })
    })
    const dialog = () => within(screen.getByRole('dialog'))
    expect(dialog().getByText('Aktuellen Entwurf ersetzen?')).toBeInTheDocument()
    expect(dialog().getByRole('button', { name: 'Speichern' })).toBeDisabled()
    expect(dialog().getByText(/wiederholbare Schritte/)).toBeInTheDocument()

    // Cancel returns to selection and keeps redo history intact.
    await act(async () => void fireEvent.click(dialog().getByRole('button', { name: 'Abbrechen' })))
    expect(onCancelled).toHaveBeenCalledOnce()
    expect(planner().canRedo).toBe(true)

    // 2. Cleared route with undo history -> protected, Save disabled with empty reason.
    await act(async () => planner().clear())
    expect(planner().waypoints).toHaveLength(0)
    expect(planner().canUndo).toBe(true)
    await act(async () => {
      page().requestGpxDraft(incoming)
    })
    expect(dialog().getByRole('button', { name: 'Speichern' })).toBeDisabled()
    expect(dialog().getByText(/Route ist leer/)).toBeInTheDocument()
    await act(async () => void fireEvent.click(dialog().getByRole('button', { name: 'Abbrechen' })))

    // 3. Single waypoint -> protected, Save disabled with single-point reason.
    await act(async () => planner().addWaypoint([47.0, 11.0]))
    expect(planner().waypoints).toHaveLength(1)
    await act(async () => {
      page().requestGpxDraft(incoming)
    })
    expect(dialog().getByRole('button', { name: 'Speichern' })).toBeDisabled()
    expect(dialog().getByText(/mindestens zwei Wegpunkte/)).toBeInTheDocument()

    // Discard switches to the new GPX draft without touching the saved route.
    await act(async () => void fireEvent.click(dialog().getByRole('button', { name: 'Verwerfen' })))
    expect(planner().draftName).toBe('Neue GPX')
    expect(planner().editingRouteId).toBeNull()
  })

  it('warns that saving and switching drops undo and allows cancellation before replacement', async () => {
    const { page, planner, server, pause } = await openSavedGpx()
    await untilSavable()
    await act(async () => planner().makeSegmentOffroad({ from: 'wp0', to: 'wp1' }, { replaceOriginals: true }))
    await untilSavable()
    await pause(true)
    const onCancelled = vi.fn()
    await act(async () => {
      page().requestGpxDraft(makeUnsavedGpxDraft('Incoming'), { onCancelled })
    })
    const dialog = () => within(screen.getByRole('dialog'))
    fireEvent.click(dialog().getByRole('button', { name: 'Speichern' }))
    expect(await screen.findByText(/Beim Wechsel geht der bisherige Verlauf verloren/)).toBeInTheDocument()
    fireEvent.click(dialog().getByRole('button', { name: 'Abbrechen' }))
    await waitFor(() => expect(onCancelled).toHaveBeenCalledOnce())
    expect(server.sent('PATCH')).toHaveLength(0)
    expect(planner().canUndo).toBe(true)
  })

  it('does not apply an old GPX selection when the tool closes during a slow save', async () => {
    const saved = makePlannedRoute({ id: 'previous', name: 'Existing route' })
    const { page, planner, pause, server } = await renderPlanner({ saved: [saved] })
    await removeWaypoint(1)
    await untilSavable()
    await pause(true)
    const release = server.holdOnce('PATCH', '/routes/previous')
    const onAccepted = vi.fn()
    const onCancelled = vi.fn()
    await act(async () => {
      page().requestGpxDraft(makeUnsavedGpxDraft('Incoming'), { onAccepted, onCancelled })
    })
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Speichern' }))
    await waitFor(() => expect(server.sent('PATCH')).toHaveLength(1))
    await pause(false)
    await release()
    await waitFor(() => expect(onCancelled).toHaveBeenCalledOnce())
    expect(onAccepted).not.toHaveBeenCalled()
    expect(planner().editingRouteId).toBe('previous')
  })

  it('supports Save-before-switch on edited saved routes, keeps both on 412 conflict, and suspends switch on tag failure for regular drafts', async () => {
    // 1. Saved route with edit -> Save hits 412 conflict -> stays on old route, no switch.
    const saved = makePlannedRoute({ id: 'saved-c', name: 'Konfliktroute' })
    const first = await renderPlanner({ saved: [saved] })
    await removeWaypoint(1)
    await untilSavable()
    first.server.routes.set('saved-c', { ...saved, version: 2 })
    const onAccepted = vi.fn()
    const onCancelled = vi.fn()
    await act(async () => {
      first.page().requestGpxDraft(makeUnsavedGpxDraft('GPX Neu'), { onAccepted, onCancelled })
    })
    await act(
      async () => void fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Speichern' })),
    )
    await waitFor(() => expect(onCancelled).toHaveBeenCalledOnce())
    expect(onAccepted).not.toHaveBeenCalled()
    expect(first.planner().editingRouteId).toBe('saved-c')

    // 2. Unsaved activity draft -> protected -> Save opens RouteSaveDialog; tag failure keeps route bound and suspends switch without creating a second route.
    const second = await renderPlanner({ draft: makePlannedRoute() })
    second.server.answerOnce('PUT', '/routes/route1/tags', () => ({ status: 500, body: {} }))
    const accepted2 = vi.fn()
    const cancelled2 = vi.fn()
    await act(async () => {
      second.page().requestGpxDraft(makeUnsavedGpxDraft('GPX Ziel'), {
        onAccepted: accepted2,
        onCancelled: cancelled2,
      })
    })
    expect(within(screen.getByRole('dialog')).getByText('Aktuellen Entwurf ersetzen?')).toBeInTheDocument()
    await act(
      async () => void fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Speichern' })),
    )
    // RouteSaveDialog is now open.
    const saveDlg = within(screen.getByRole('dialog'))
    fireEvent.change(saveDlg.getByPlaceholderText(/Alpenüberquerung/), { target: { value: 'Alt-Entwurf' } })
    await pressSaveInDialog()

    // Tag failure keeps dialog open and route1 bound; switch has not happened.
    expect(await screen.findByText('Tags wurden nicht gespeichert')).toBeInTheDocument()
    expect(second.planner().editingRouteId).toBe('route1')
    expect(accepted2).not.toHaveBeenCalled()
    expect(second.server.sent('POST', '/routes').filter(r => r.path === '/routes')).toHaveLength(1)

    // Retrying inside RouteSaveDialog updates route1 (no second POST /routes), saves tags, and completes the switch.
    await pressSaveInDialog()
    await waitFor(() => expect(accepted2).toHaveBeenCalledOnce())
    expect(second.server.sent('POST', '/routes').filter(r => r.path === '/routes')).toHaveLength(1)
    expect(second.server.sent('PATCH', '/routes/route1')).toHaveLength(1)
    expect(second.planner().draftName).toBe('GPX Ziel')
    expect(second.planner().editingRouteId).toBeNull()
  })

  it('prevents a stale slow route load from replacing an accepted GPX draft', async () => {
    const slowRoute = makePlannedRoute({ id: 'slow-1', name: 'Langsam' })
    const { page, planner, arrive } = await renderPlanner({ saved: [slowRoute], slow: true })
    // While loadingRoute is true, requestGpxDraft refuses to interrupt.
    expect(page().requestGpxDraft(makeUnsavedGpxDraft('GPX'))).toBe(false)
    // Once close cancels the pending load, accepting a GPX draft cannot be overwritten by the late arrival.
    await act(async () => page().sidebar.handlePlannerClose())
    await act(async () => {
      page().requestGpxDraft(makeUnsavedGpxDraft('GPX'))
    })
    await arrive()
    expect(planner().draftName).toBe('GPX')
    expect(planner().editingRouteId).toBeNull()
  })
})
