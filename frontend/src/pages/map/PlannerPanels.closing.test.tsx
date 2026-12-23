import { act, fireEvent, screen, within } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { warnsBeforeUnload } from '@/test-utils/warnsBeforeUnload'
import {
  button,
  makePlannedRoute,
  removeWaypoint,
  renderPlanner,
  saveButton,
  untilSavable,
} from './planner.test-support'

afterEach(() => vi.unstubAllGlobals())

const click = (element: Element) => act(async () => void fireEvent.click(element))
const close = () => click(screen.getByTitle('Schließen'))
const question = () => screen.queryByRole('dialog')
const saved = () => makePlannedRoute({ id: 'a', name: 'Seerunde' })

describe('Closing the route planner', () => {
  it.each(['saved', 'draft'])('does not ask about an unchanged route (%s)', async kind => {
    const { planner, page } = await renderPlanner(kind === 'saved' ? { saved: [saved()] } : { draft: saved() })
    expect(warnsBeforeUnload()).toBe(false)
    await close()
    expect(question()).not.toBeInTheDocument()
    expect(page().plannerActive).toBe(false)
    expect(planner()).toMatchObject({ waypoints: [], canUndo: false })
  })

  it('asks about unsaved changes and keeps them on request', async () => {
    const { planner, page } = await renderPlanner({ saved: [saved()] })
    await removeWaypoint(1)
    expect(warnsBeforeUnload()).toBe(true)
    await close()
    expect(question()).toHaveTextContent('Änderungen verwerfen?')
    await click(within(question()!).getByRole('button', { name: 'Weiter planen' }))
    expect(question()).not.toBeInTheDocument()
    expect(planner().waypoints).toHaveLength(2)

    await close()
    await click(within(question()!).getByRole('button', { name: 'Verwerfen' }))
    expect(page().plannerActive).toBe(false)
    expect(planner()).toMatchObject({ waypoints: [], canUndo: false })
    expect(warnsBeforeUnload()).toBe(false)
  })

  it.each(['undoing', 'saving'])('no longer asks after %s the change', async how => {
    const { page } = await renderPlanner({ saved: [saved()] })
    await removeWaypoint(1)
    if (how === 'undoing') {
      await click(button('Rückgängig: Punkt gelöscht'))
    } else {
      await untilSavable()
      await click(saveButton())
      await screen.findByText('Route aktualisiert')
    }
    expect(warnsBeforeUnload()).toBe(false)
    await close()
    expect(page().plannerActive).toBe(false)
  })

  it('withdraws the question when the route is saved meanwhile', async () => {
    const { server, planner, page } = await renderPlanner({ saved: [saved()] })
    await removeWaypoint(1)
    await untilSavable()
    const release = server.holdOnce('PATCH', '/routes/a')
    await click(saveButton())
    await close()
    expect(question()).toBeInTheDocument()
    await release()
    await screen.findByText('Route aktualisiert')
    expect(question()).not.toBeInTheDocument()
    expect(page().plannerActive).toBe(true)
    expect(planner().waypoints).toHaveLength(2)
  })

  it('never asks when the panel is folded away', async () => {
    const { planner, page } = await renderPlanner({ saved: [saved()] })
    await removeWaypoint(1)
    await act(async () => page().togglePlanner())
    expect(question()).not.toBeInTheDocument()
    expect(page()).toMatchObject({ plannerActive: true, plannerPanelOpen: false })
    expect(planner().waypoints).toHaveLength(2)
  })
})
