import { act, fireEvent, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { makePlannedRoute, renderPlanner, saveButton, untilSavable } from './planner.test-support'

afterEach(() => vi.unstubAllGlobals())

const failure = { status: 500, body: { title: 'Internal Error', detail: 'failed to save' } }

describe('Saving in the route planner', () => {
  it('reports when saving an existing route fails', async () => {
    const { server } = await renderPlanner({ saved: [makePlannedRoute({ id: 'known', name: 'Seerunde' })] })
    server.answerOnce('PATCH', '/routes/known', () => failure)
    await untilSavable()
    await act(async () => void fireEvent.click(saveButton()))
    expect(await screen.findByText('Fehler beim Speichern')).toBeInTheDocument()

    await act(async () => void fireEvent.click(saveButton()))
    await waitFor(() => expect(screen.queryByText('Fehler beim Speichern')).not.toBeInTheDocument())
  })

  it('reports when the elevations of an old route cannot be loaded again', async () => {
    const route = makePlannedRoute({ id: 'known', name: 'Seerunde', route_schema_version: 0 })
    for (const segment of route.segments) delete segment.elevation_profile
    const { server, planner } = await renderPlanner({ saved: [route] })
    await untilSavable()
    server.answerOnce('POST', '/elevation/profile', () => failure)
    await act(async () => void (await planner().forceMigrateAndSave()))
    expect(await screen.findByText('Versuche es später noch einmal.')).toBeInTheDocument()
    expect(server.sent('PATCH')).toHaveLength(0)
  })
})
