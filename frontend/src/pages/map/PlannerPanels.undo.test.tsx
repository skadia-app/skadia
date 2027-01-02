import { act, fireEvent, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  button,
  fitRoute,
  makePlannedRoute,
  removeWaypoint,
  renderPlanner,
  saveButton,
  saveNewRoute,
  untilSavable,
} from './planner.test-support'

afterEach(() => vi.unstubAllGlobals())

const click = (element: Element) => act(async () => void fireEvent.click(element))
const press = (key: object, target: Element = document.body) => act(async () => void fireEvent.keyDown(target, key))
const UNDO = { key: 'z', ctrlKey: true }
const REDO = { key: 'Z', ctrlKey: true, shiftKey: true }
const saved = (overrides = {}) => makePlannedRoute({ id: 'a', name: 'Seerunde', ...overrides })
const message = (title: string) => screen.queryAllByRole('alert').filter(alert => alert.textContent?.includes(title))

describe('Undo in the route planner', () => {
  it('respects cycling bans until confirmation and restores focus on Escape', async () => {
    const { planner, server, page } = await renderPlanner({ draft: makePlannedRoute({ routing_engine: 'badrouter' }) })
    const toggle = await screen.findByRole('checkbox', { name: 'Radverbote auf Wegen ignorieren' })
    toggle.focus()
    await click(toggle)
    expect(button('Abbrechen')).toHaveFocus()
    await press({ key: 'Escape' }, button('Abbrechen'))
    expect(toggle).toHaveFocus()
    expect(toggle).not.toBeChecked()
    expect(server.sent('POST', '/routing/route-internal')).toHaveLength(0)
    await click(toggle)
    await click(button('Radverbote ignorieren'))
    await untilSavable()
    expect(toggle).toBeChecked()
    const requests = server.sent('POST', '/routing/route-internal')
    expect(requests).toHaveLength(2)
    for (const { body } of requests) expect(body.ignore_path_bans).toBe(true)
    expect(planner().ignorePathBans).toBe(true)
    expect(screen.getByText(/Radverbote auf Wegen werden ignoriert/)).toBeVisible()
    act(() => page().dialogs.setRouteSuggestions([]))
    await click(toggle)
    expect(page().dialogs.routeSuggestions).toBeNull()
    expect(screen.queryByRole('dialog')).toBeNull()
    await press(UNDO)
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(toggle).toBeChecked()
    await press(REDO)
    expect(toggle).not.toBeChecked()
    await click(toggle)
    await click(button('Abbrechen'))
    expect(planner().ignorePathBans).toBe(false)
  })

  it('names the next step at the buttons and follows clicks and keys', async () => {
    const { planner } = await renderPlanner({ saved: [saved()] })
    expect(button('Rückgängig')).toHaveAttribute('aria-disabled', 'true')
    expect(button('Wiederholen')).toHaveAttribute('aria-disabled', 'true')

    await removeWaypoint(1)
    await click(button('Rückgängig: Punkt gelöscht'))
    expect(planner().waypoints).toHaveLength(3)
    await click(button('Wiederholen: Punkt gelöscht'))
    expect(planner().waypoints).toHaveLength(2)

    await press(UNDO)
    expect(planner().waypoints).toHaveLength(3)
    await press(REDO)
    expect(planner().waypoints).toHaveLength(2)
    // On a slider, the keys belong to the planner. An open dialog blocks them.
    await press(UNDO, screen.getAllByRole('slider')[0])
    expect(planner().waypoints).toHaveLength(3)
  })

  it('leaves the keys to an open dialog', async () => {
    const { planner } = await renderPlanner({ draft: makePlannedRoute() })
    await removeWaypoint(1)
    await untilSavable()
    await click(saveButton())
    await press(UNDO, screen.getByRole('dialog'))
    expect(planner().waypoints).toHaveLength(2)
  })

  it('offers undo after clearing until the next change', async () => {
    const { planner } = await renderPlanner({ saved: [saved()] })
    await click(screen.getByTitle('Route leeren'))
    expect(planner().waypoints).toEqual([])
    expect(screen.getByText('Route planen')).toBeInTheDocument()
    const [cleared] = message('Route geleert')
    await click(Array.from(cleared.querySelectorAll('button')).find(b => b.textContent === 'Rückgängig')!)
    expect(planner().waypoints).toHaveLength(3)
    expect(screen.getByText('Route: Seerunde')).toBeInTheDocument()
    expect(message('Route geleert')).toHaveLength(0)

    // Not after redo, only after the step itself.
    await press(REDO)
    expect(planner().waypoints).toEqual([])
    expect(message('Route geleert')).toHaveLength(0)
  })

  it.each(['a new point', 'leaving the map'])('removes the offer with %s', async change => {
    const { planner, leaveMap } = await renderPlanner({ saved: [saved()] })
    await click(screen.getByTitle('Route leeren'))
    expect(message('Route geleert')).toHaveLength(1)
    if (change === 'a new point') await act(async () => planner().addWaypoint([47, 11]))
    else await leaveMap()
    expect(message('Route geleert')).toHaveLength(0)
  })

  it('offers undo after a suggestion has replaced a route, but not on an empty map', async () => {
    const suggestion = {
      geojson: {
        type: 'FeatureCollection',
        features: [
          {
            type: 'Feature',
            geometry: {
              type: 'LineString',
              coordinates: [
                [11, 47],
                [11.1, 47.1],
              ],
            },
          },
        ],
      },
      distance_m: 1000,
      ascent_m: 10,
      descent_m: 5,
    }
    const { planner } = await renderPlanner()
    const apply = () => act(async () => planner().loadSuggestion(suggestion as never))
    await apply()
    expect(planner().waypoints).toHaveLength(2)
    expect(message('Vorschlag übernommen')).toHaveLength(0)
    await apply()
    expect(message('Vorschlag übernommen')).toHaveLength(1)
  })

  it('returns to a saved route after another one was planned and saved', async () => {
    const { server, planner } = await renderPlanner({ saved: [saved({ sport_type: 'hiking', sub_type: null })] })
    await untilSavable()
    fitRoute.mockClear()
    await click(screen.getByTitle('Route leeren'))
    for (const lat of [46, 46.1]) await act(async () => planner().addWaypoint([lat, 10]))
    await saveNewRoute('Talrunde')
    expect(screen.getByText('Route: Talrunde')).toBeInTheDocument()

    while (planner().waypoints.length !== 3) await press(UNDO)
    expect(screen.getByText('Route: Seerunde')).toBeInTheDocument()
    expect(planner().hasUnsavedChanges).toBe(false)
    await removeWaypoint(1)
    await untilSavable()
    await click(saveButton())
    await waitFor(() => expect(server.sent('PATCH')).toHaveLength(1))
    expect(server.sent('PATCH')[0]).toMatchObject({
      path: '/routes/a',
      ifMatch: '"1"',
      body: { sport_type: 'hiking' },
    })
    expect(server.routes.size).toBe(2)
    expect(fitRoute).not.toHaveBeenCalled()
  })

  it('starts over with the state of the server after a conflict', async () => {
    const { server, planner } = await renderPlanner({ saved: [saved()] })
    await removeWaypoint(1)
    await act(async () => planner().moveWaypoint('wp2', [47.3, 11.3]))
    await press(UNDO)
    await untilSavable()
    server.routes.set('a', saved({ name: 'Seerunde 2', version: 5 }))
    await click(saveButton())
    await click(await screen.findByRole('button', { name: 'Neu laden' }))
    expect(screen.getByText('Route: Seerunde 2')).toBeInTheDocument()
    expect(planner()).toMatchObject({ canUndo: false, canRedo: false, hasUnsavedChanges: false })
    expect(planner().waypoints).toHaveLength(3)
  })
})
