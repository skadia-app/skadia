import { act, fireEvent, screen, waitFor } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { button, makePlannedRoute, removeWaypoint, renderPlanner } from './planner.test-support'

afterEach(() => vi.unstubAllGlobals())

it.each(['Erneut versuchen', 'Offroad-Segment anlegen', 'Abbrechen'])(
  'keeps the keyboard focus in the panel after “%s” removed the notice',
  async name => {
    const { server } = await renderPlanner({ draft: makePlannedRoute() })
    server.answerOnce('POST', '/routing/route-internal', () => ({ body: { status: 'timeout' } }))
    await removeWaypoint(1)
    const notice = await screen.findByRole('alert')
    const area = notice.parentElement
    button(name).focus()
    await act(async () => void fireEvent.click(button(name)))

    await waitFor(() => expect(screen.queryByRole('alert')).not.toBeInTheDocument())
    expect(area).toHaveFocus()
  },
)
