import { act, fireEvent, screen, waitFor, within } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  fitRoute,
  makePlannedRoute,
  openSaveDialog,
  pressSaveInDialog,
  removeWaypoint,
  renderPlanner,
  saveButton,
  saveNewRoute,
  untilSavable,
} from './planner.test-support'

afterEach(() => vi.unstubAllGlobals())

const failure = { status: 500, body: { title: 'Internal Error', detail: 'failed to save' } }

describe('Saving in the route planner', () => {
  it('saves a new route completely and then updates it', async () => {
    const { server, planner } = await renderPlanner({ draft: makePlannedRoute() })
    await untilSavable()
    const { segments } = planner()
    await act(async () => void fireEvent.click(saveButton()))
    const dialog = within(screen.getByRole('dialog'))
    fireEvent.change(dialog.getByPlaceholderText(/Alpenüberquerung/), { target: { value: ' Seerunde ' } })
    fireEvent.change(dialog.getByRole('combobox'), { target: { value: 'cycling:mountain' } })
    fireEvent.click(dialog.getByRole('checkbox'))
    await pressSaveInDialog()

    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(server.sent('POST', '/routes')).toHaveLength(1)
    expect(server.sent('POST', '/routes')[0].body).toMatchObject({
      name: 'Seerunde',
      sport_type: 'cycling',
      sub_type: 'mountain',
      is_electric: true,
      profile: 'gravel',
      routing_engine: 'badrouter',
      total_distance_m: 2000,
      total_elevation_gain: 40,
      elevation_profile: expect.arrayContaining([{ dist_m: 2000, ele_m: 510 }]),
    })
    expect(screen.getByText('Route: Seerunde')).toBeInTheDocument()
    expect(saveButton()).toHaveTextContent('Aktualisieren')
    // The planner keeps its own state instead of loading the route.
    expect(planner().segments).toBe(segments)

    await removeWaypoint(1)
    await untilSavable()
    await act(async () => void fireEvent.click(saveButton()))
    await waitFor(() => expect(server.sent('PATCH')).toHaveLength(1))
    const [update] = server.sent('PATCH')
    expect(update).toMatchObject({
      path: '/routes/route1',
      ifMatch: '"1"',
      body: { sub_type: 'mountain', is_electric: true },
    })
    expect(update.body).not.toHaveProperty('name')
    expect(server.sent('POST', '/routes')).toHaveLength(1)
  })

  it.each(['unknown', 'skiing'])('asks for the sport of a new route with the sport %s', async sport_type => {
    const { server } = await renderPlanner({ draft: makePlannedRoute({ sport_type, sub_type: null }) })
    await openSaveDialog()
    const dialog = within(screen.getByRole('dialog'))
    fireEvent.change(dialog.getByPlaceholderText(/Alpenüberquerung/), { target: { value: 'Seerunde' } })
    expect(dialog.getByRole('combobox')).toHaveDisplayValue('Sportart wählen')
    expect(dialog.getByRole('button', { name: 'Speichern' })).toBeDisabled()

    fireEvent.change(dialog.getByRole('combobox'), { target: { value: 'hiking:' } })
    expect(dialog.queryByRole('option', { name: 'Sportart wählen' })).not.toBeInTheDocument()
    await pressSaveInDialog()
    expect(server.sent('POST', '/routes')[0].body).toMatchObject({ sport_type: 'hiking', sub_type: null })
  })

  it('does not create the route again when its tags could not be saved', async () => {
    const { server } = await renderPlanner({ draft: makePlannedRoute() })
    server.answerOnce('PUT', '/routes/route1/tags', () => failure)
    await openSaveDialog()
    fireEvent.change(screen.getByPlaceholderText(/Alpenüberquerung/), { target: { value: 'Seerunde' } })
    fireEvent.change(screen.getByPlaceholderText(/Markdown/), { target: { value: 'Rund um den See' } })
    await pressSaveInDialog()
    expect(server.routes.get('route1')).toMatchObject({ description: 'Rund um den See', difficulty: null })

    expect(await screen.findByText('Tags wurden nicht gespeichert')).toBeInTheDocument()
    expect(screen.getByRole('dialog')).toBeInTheDocument()

    // Details removed in the meantime must not stay in the route.
    fireEvent.change(screen.getByPlaceholderText(/Markdown/), { target: { value: '' } })
    await pressSaveInDialog()
    expect(server.sent('POST', '/routes')).toHaveLength(1)
    expect(server.sent('PATCH')).toHaveLength(1)
    expect(server.routes.get('route1')).toMatchObject({ description: null, difficulty: null })
    expect(server.sent('PUT', '/routes/route1/tags')).toHaveLength(2)
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(screen.queryByText('Tags wurden nicht gespeichert')).not.toBeInTheDocument()
  })

  it('does not advise to save the tags again after the dialog was closed', async () => {
    const { server } = await renderPlanner({ draft: makePlannedRoute() })
    server.answerOnce('PUT', '/routes/route1/tags', () => failure)
    await saveNewRoute('Seerunde')
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Abbrechen' }))

    expect(screen.getByText('Tags wurden nicht gespeichert')).toBeInTheDocument()
    expect(screen.getByText('Die Route ist gespeichert, aber ohne die Tags.')).toBeInTheDocument()
    expect(screen.queryByText(/Speichere noch einmal/)).not.toBeInTheDocument()
  })

  it('leaves an open sport out when it updates a route', async () => {
    const route = makePlannedRoute({ id: 'known', sport_type: 'unknown', sub_type: null })
    const { server } = await renderPlanner({ saved: [route] })
    await untilSavable()
    await act(async () => void fireEvent.click(saveButton()))
    await waitFor(() => expect(server.sent('PATCH')).toHaveLength(1))
    expect(server.sent('PATCH')[0].body).not.toHaveProperty('sport_type')
    expect(server.sent('PATCH')[0].body).not.toHaveProperty('sub_type')
  })

  it('keeps the message about a later failure when the dialog is closed', async () => {
    const { server } = await renderPlanner({ draft: makePlannedRoute() })
    server.answerOnce('PUT', '/routes/route1/tags', () => failure)
    await saveNewRoute('Seerunde')
    server.answerOnce('PATCH', '/routes/route1', () => failure)
    await pressSaveInDialog()
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Abbrechen' }))

    expect(screen.getByText('Fehler beim Speichern')).toBeInTheDocument()
    expect(screen.queryByText('Tags wurden nicht gespeichert')).not.toBeInTheDocument()
  })

  it('saves twice in a row without a conflict with itself', async () => {
    const { server, planner } = await renderPlanner({ saved: [makePlannedRoute({ id: 'known', name: 'Seerunde' })] })
    await untilSavable()
    const release = server.holdOnce('PATCH', '/routes/known')
    await act(async () => {
      planner().profile.saveRoute()
      planner().profile.saveRoute()
    })
    expect(server.sent('PATCH')).toHaveLength(1)
    await release()
    await waitFor(() => expect(server.routes.get('known')?.version).toBe(3))
    expect(server.sent('PATCH').map(request => request.ifMatch)).toEqual(['"1"', '"2"'])
  })

  it('reports missing elevations once and only for the planned route', async () => {
    const route = makePlannedRoute({ id: 'known', name: 'Seerunde', route_schema_version: 0 })
    for (const segment of route.segments) delete segment.elevation_profile
    const { server, planner, arrive } = await renderPlanner({ saved: [route], slow: true })
    server.answerAlways('POST', '/elevation/profile', async () => {
      await screen.findByText('Route: Seerunde')
      return failure
    })
    await arrive()
    expect(await screen.findByText(/Höhenprofil bleibt unvollständig/)).toBeInTheDocument()
    for (let i = 0; i < 2; i++) await act(async () => void (await planner().forceMigrateAndSave()))
    expect(screen.getAllByText('Versuche es später noch einmal.')).toHaveLength(1)

    await act(async () => planner().clear())
    expect(screen.queryByText('Höhenprofil-Migration fehlgeschlagen')).not.toBeInTheDocument()
  })

  it('stores the profile of the router that calculated the route', async () => {
    const route = makePlannedRoute({ id: 'known', routing_engine: 'brouter', profile: 'fastbike', is_commute: true })
    const { server } = await renderPlanner({ saved: [route] })
    await untilSavable()
    await act(async () => void fireEvent.click(saveButton()))
    await waitFor(() => expect(server.sent('PATCH')).toHaveLength(1))
    expect(server.sent('PATCH')[0].body).toMatchObject({
      routing_engine: 'brouter',
      profile: 'fastbike',
      is_commute: true,
      is_indoor: false,
      is_virtual: false,
    })
  })

  it.each(['new', 'existing'])('reports when saving a %s route fails', async kind => {
    const route = makePlannedRoute({ id: 'known', name: 'Seerunde' })
    const { server } = await renderPlanner(kind === 'new' ? { draft: route } : { saved: [route] })
    if (kind === 'new') {
      server.answerOnce('POST', '/routes', () => failure)
      await saveNewRoute('Seerunde')
    } else {
      server.answerOnce('PATCH', '/routes/known', () => failure)
      await untilSavable()
      await act(async () => void fireEvent.click(saveButton()))
    }
    expect(await screen.findByText('Fehler beim Speichern')).toBeInTheDocument()
    expect(screen.queryAllByRole('dialog')).toHaveLength(kind === 'new' ? 1 : 0)

    if (kind === 'new') await pressSaveInDialog()
    else await act(async () => void fireEvent.click(saveButton()))
    await waitFor(() => expect(screen.queryByText('Fehler beim Speichern')).not.toBeInTheDocument())
  })

  it('waits until the route has been calculated', async () => {
    const { server } = await renderPlanner({ saved: [makePlannedRoute({ id: 'known', name: 'Seerunde' })] })
    await untilSavable()
    const release = server.holdOnce('POST', '/routing/route-internal')
    await removeWaypoint(1)
    expect(saveButton()).toBeDisabled()
    expect(saveButton()).toHaveAttribute('title', 'Speichern geht, sobald Strecke und Höhendaten geladen sind')
    await release()
    await untilSavable()
    expect(saveButton()).not.toHaveAttribute('title')
  })

  it('names the route that saving updates', async () => {
    const { planner } = await renderPlanner({ saved: [makePlannedRoute({ id: 'known', name: 'Seerunde' })] })
    expect(screen.getByText('Route: Seerunde')).toBeInTheDocument()
    expect(saveButton()).toHaveTextContent('Aktualisieren')
    await act(async () => planner().clear())
    expect(screen.getByText('Route planen')).toBeInTheDocument()
    expect(saveButton()).toHaveTextContent('Speichern')
  })

  it('moves the map to a route when it is opened, not when it is saved', async () => {
    await renderPlanner({ saved: [makePlannedRoute({ id: 'known', name: 'Seerunde' })] })
    expect(fitRoute).toHaveBeenCalledTimes(1)

    await renderPlanner({ draft: makePlannedRoute() })
    expect(fitRoute).toHaveBeenCalledTimes(1)
    await saveNewRoute('Seerunde')
    await untilSavable()
    expect(fitRoute).toHaveBeenCalledTimes(1)
  })

  it('does not move the map to a route that was cleared before the map was there', async () => {
    const { planner, showMap } = await renderPlanner({ draft: makePlannedRoute(), mapReady: false })
    await act(async () => planner().clear())
    await showMap()
    await act(async () => {
      planner().addWaypoint([47, 11])
      planner().addWaypoint([47.1, 11.1])
    })
    await untilSavable()
    expect(fitRoute).not.toHaveBeenCalled()

    await (await renderPlanner({ draft: makePlannedRoute(), mapReady: false })).showMap()
    expect(fitRoute).toHaveBeenCalledTimes(1)
  })

  it('gives up a route that arrives after the planner was closed', async () => {
    const route = makePlannedRoute({ id: 'known', name: 'Seerunde' })
    const { planner, page, arrive } = await renderPlanner({ saved: [route], slow: true })
    await act(async () => page().sidebar.handlePlannerClose())
    await arrive()
    expect(planner().waypoints).toHaveLength(0)
    expect(planner().editingRouteId).toBeNull()
  })

  it('closes the dialog for a new route when the opened route arrives', async () => {
    const route = makePlannedRoute({ id: 'known', name: 'Seerunde' })
    const { planner, arrive } = await renderPlanner({ saved: [route], slow: true })
    await act(async () => planner().loadRouteDraft(makePlannedRoute()))
    await openSaveDialog()
    await arrive()
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(planner().editingRouteId).toBe('known')
  })

  describe('of a route that was changed elsewhere', () => {
    const CONFLICT = 'Route wurde anderswo geändert'
    async function saveOutdated() {
      const planned = await renderPlanner({ saved: [makePlannedRoute({ id: 'known', name: 'Seerunde' })] })
      const { routes } = planned.server
      routes.set('known', { ...routes.get('known')!, name: 'Bergrunde', version: 2 })
      await untilSavable()
      return planned
    }

    it('offers the other version until another route is planned', async () => {
      const { planner } = await saveOutdated()
      await act(async () => void fireEvent.click(saveButton()))
      expect(await screen.findByText(CONFLICT)).toBeInTheDocument()

      await act(async () => planner().clear())
      expect(screen.queryByText(CONFLICT)).not.toBeInTheDocument()
    })

    it('withdraws the reload action when the route has been edited again', async () => {
      await saveOutdated()
      await act(async () => void fireEvent.click(saveButton()))
      await screen.findByRole('button', { name: 'Neu laden' })
      await removeWaypoint(1)
      expect(screen.queryByRole('button', { name: 'Neu laden' })).not.toBeInTheDocument()
    })

    it('saves the other version after loading it', async () => {
      const { server } = await saveOutdated()
      await act(async () => void fireEvent.click(saveButton()))
      await act(async () => void fireEvent.click(await screen.findByRole('button', { name: 'Neu laden' })))
      expect(screen.queryByText(CONFLICT)).not.toBeInTheDocument()

      await untilSavable()
      await act(async () => void fireEvent.click(saveButton()))
      await waitFor(() => expect(server.routes.get('known')?.version).toBe(3))
    })

    it('closes the dialog for a new route when the other version is loaded', async () => {
      const { server } = await renderPlanner({ draft: makePlannedRoute() })
      server.answerOnce('PUT', '/routes/route1/tags', () => failure)
      await saveNewRoute('Seerunde')
      server.routes.set('route1', { ...server.routes.get('route1')!, name: 'Bergrunde', version: 2 })
      await pressSaveInDialog()
      await act(async () => void fireEvent.click(screen.getByText('Neu laden')))
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
      expect(screen.getByText('Route: Bergrunde')).toBeInTheDocument()
    })

    it.each(['cleared', 'left'])('names the route after the planner was %s, without offering to reload', async way => {
      const { server, planner, leaveMap } = await saveOutdated()
      const release = server.holdOnce('PATCH', '/routes/known')
      await act(async () => void fireEvent.click(saveButton()))
      if (way === 'cleared') await act(async () => planner().clear())
      else await leaveMap()
      await release()
      expect(await screen.findByText('„Seerunde“ wurde nicht gespeichert')).toBeInTheDocument()
      expect(screen.getByText(CONFLICT)).toBeInTheDocument()
      expect(screen.queryByRole('button', { name: 'Neu laden' })).not.toBeInTheDocument()
    })
  })
})
