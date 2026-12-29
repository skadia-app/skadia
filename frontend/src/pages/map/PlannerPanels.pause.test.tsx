import { act, fireEvent, screen, waitFor } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { makeFakeSuggestion } from '@/test-utils/routeFixtures'
import {
  fitRoute,
  makePlannedRoute,
  removeWaypoint,
  renderPlanner,
  saveButton,
  untilSavable,
} from './planner.test-support'

afterEach(() => vi.unstubAllGlobals())

const undo = () => fireEvent.keyDown(document.body, { key: 'z', ctrlKey: true })
const redo = () => fireEvent.keyDown(document.body, { key: 'Z', shiftKey: true, metaKey: true })

it.each([true, false])(
  'keeps the selection, saved route and history while a leg finishes (panel open: %s)',
  async open => {
    const { page, server, planner, pause } = await renderPlanner({ saved: [makePlannedRoute()] })
    const release = server.holdOnce('POST', '/routing/route-internal')
    await removeWaypoint(1)
    const sticky = { kind: 'surface', key: 'gravel' } as const
    await act(async () => {
      if (!open) page().togglePlanner()
      page().profile.highlight.handleClick(sticky)
      page().profile.highlight.setHover({ kind: 'highway', key: 'path' })
      planner().togglePin('mtb')
    })
    expect(planner().isCalculating).toBe(true)
    expect(page().canPause).toBe(true)
    const { revision, editSession, editingRouteId } = planner()
    await pause(true)
    expect(page().undoControls.canUndo).toBe(false)
    expect(undo()).toBe(true)
    fireEvent.keyDown(document.body, { key: 'Escape' })
    await release()
    await waitFor(() => expect(planner().isCalculating).toBe(false))
    expect(planner()).toMatchObject({ revision, editSession, editingRouteId, scalePin: 'mtb' })
    expect(page().profile.highlight.effective).toEqual(sticky)
    expect(page().plannerPanelOpen).toBe(open)
    expect(fitRoute).toHaveBeenCalledTimes(1)
    await pause(false)
    expect(undo()).toBe(false)
    expect(planner().waypoints).toHaveLength(3)
    await pause(true)
    expect(redo()).toBe(true)
    expect(planner().waypoints).toHaveLength(3)
    await pause(false)
    expect(redo()).toBe(false)
    expect(planner().waypoints).toHaveLength(2)
  },
)

it('drops an outstanding fit and ignores earlier chart events and undo offers', async () => {
  const { page, planner, pause, showMap } = await renderPlanner({ draft: makePlannedRoute(), mapReady: false })
  const { profile } = page()
  await pause(true)
  await showMap()
  profile.handleProfileBrushReset()
  profile.handleProfileHover(0.5)
  profile.handleProfileBrushZoom(0, 1000)
  expect(page().routePlannerMapRef.current!.fitBoundsToBBox).not.toHaveBeenCalled()
  expect(page().routePlannerMapRef.current!.setHoverPoint).not.toHaveBeenCalled()
  await pause(false)
  expect(fitRoute).not.toHaveBeenCalled()

  await act(async () => planner().clear())
  const { onUndo } = page().undoControls
  expect(screen.getByText('Route geleert')).toBeInTheDocument()
  await pause(true)
  expect(screen.queryByText('Route geleert')).not.toBeInTheDocument()
  onUndo()
  expect(planner().waypoints).toHaveLength(0)
  await pause(false)
  undo()
  expect(planner().waypoints).toHaveLength(3)
})

it('waits for loading, dialogs and saving, and withdraws a conflict reload during a pause', async () => {
  const route = makePlannedRoute()
  const { page, arrive, server, pause, planner } = await renderPlanner({ saved: [route], slow: true })
  expect(page().canPause).toBe(false)
  await arrive()
  await untilSavable()
  expect(page().canPause).toBe(true)
  await act(async () => page().dialogs.setShowSuggestionDialog(true))
  expect(page().canPause).toBe(false)
  const { showSuggestions } = page().dialogs
  await act(async () => page().dialogs.setShowSuggestionDialog(false))
  const release = server.holdOnce('PATCH', '/routes/draft')
  server.routes.set(route.id, { ...route, version: 2 })
  await act(async () => void fireEvent.click(saveButton()))
  await waitFor(() => expect(page().canPause).toBe(false))
  await release()
  await screen.findByRole('button', { name: 'Neu laden' })
  await waitFor(() => expect(page().canPause).toBe(true))
  const { editSession } = planner()
  await pause(true)
  expect(screen.queryByRole('button', { name: 'Neu laden' })).not.toBeInTheDocument()
  await act(async () =>
    showSuggestions({ suggestions: [makeFakeSuggestion()], coverage_available: true, partial_search: false }),
  )
  await pause(false)
  await act(async () =>
    showSuggestions({ suggestions: [makeFakeSuggestion()], coverage_available: true, partial_search: false }),
  )
  expect(page().dialogs.routeSuggestions).toBeNull()
  expect(planner().editSession).toBe(editSession)
})

it('withdraws migration actions and waits for an explicit migration before pausing', async () => {
  const route = makePlannedRoute({ name: 'Runde', route_schema_version: 0 })
  for (const segment of route.segments) delete segment.elevation_profile
  const { page, arrive, server, pause } = await renderPlanner({ saved: [route], slow: true })
  server.answerAlways('POST', '/elevation/profile', async () => {
    await screen.findByText('Route: Runde')
    return { status: 500, body: {} }
  })
  await arrive()
  await screen.findByText(/Höhenprofil bleibt unvollständig/)
  await act(async () => page().profile.handleProfileHover(0.5))
  expect(screen.getByText('Re-Migrieren')).toBeInTheDocument()
  await pause(true)
  expect(screen.queryByText('Re-Migrieren')).not.toBeInTheDocument()
  expect(server.sent('PATCH')).toHaveLength(0)
  await pause(false)
  const release = server.holdOnce('POST', '/elevation/profile')
  await act(async () => page().profile.handleProfileHover(0.5))
  await act(async () => void fireEvent.click(screen.getByText('Re-Migrieren')))
  expect(page().canPause).toBe(false)
  await release()
  await waitFor(() => expect(page().canPause).toBe(true))
})

it('waits for the profile dialog and for a save that outlives it', async () => {
  const { page, server } = await renderPlanner({ draft: makePlannedRoute({ routing_engine: 'badrouter' }) })
  const open = async () => {
    fireEvent.pointerDown(await screen.findByTitle('Profilverwaltung'), { button: 0, ctrlKey: false })
    const save = await screen.findByRole('menuitem', { name: /Profil speichern/ })
    await waitFor(() => expect(save).not.toHaveAttribute('aria-disabled'))
    fireEvent.click(save)
    return screen.findByPlaceholderText('Profilname...')
  }

  expect(page().canPause).toBe(true)
  const name = await open()
  expect(page().canPause).toBe(false)
  fireEvent.keyDown(name, { key: 'Escape' })
  expect(page().canPause).toBe(true)

  const release = server.holdOnce('POST', '/routing/profiles')
  fireEvent.change(await open(), { target: { value: 'Testprofil' } })
  fireEvent.click(screen.getByRole('button', { name: 'OK' }))
  await waitFor(() => expect(server.sent('POST', '/routing/profiles')).toHaveLength(1))
  fireEvent.click(screen.getByRole('button', { name: 'Abbruch' }))
  expect(screen.queryByPlaceholderText('Profilname...')).not.toBeInTheDocument()
  expect(page().canPause).toBe(false)
  await release()
  await screen.findByText('Profil gespeichert')
  await waitFor(() => expect(page().canPause).toBe(true))
})
