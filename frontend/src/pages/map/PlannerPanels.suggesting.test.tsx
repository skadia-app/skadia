import { act, fireEvent, screen, within } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { button, renderPlanner } from './planner.test-support'

afterEach(() => vi.unstubAllGlobals())

const click = (element: Element) => act(async () => void fireEvent.click(element))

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
  ascent_target_achieved: true,
  distance_target_achieved: true,
}

const profile = {
  id: 'trekking',
  name: 'trekking',
  engine: 'badrouter',
  base_profile: 'trekking',
  sport_types: ['cycling'],
  predicates: [{ sport: 'cycling' }],
  source: 'system',
  config: null,
  editable: false,
}

it.each([
  { screen: 'phone', wide: false, panelOpen: false },
  { screen: 'large screen', wide: true, panelOpen: true },
])('makes room for the suggested routes only on a $screen', async ({ wide, panelOpen }) => {
  vi.stubGlobal('matchMedia', () => ({ matches: wide, addEventListener: vi.fn(), removeEventListener: vi.fn() }))
  const { server, page } = await renderPlanner()
  server.answerAlways('GET', '/routing/profiles', () => ({ body: { profiles: [profile] } }))
  await act(async () => page().togglePlanner())
  server.answerOnce('POST', '/routes/suggest', () => ({
    body: { suggestions: [suggestion], coverage_available: true, partial_search: false },
  }))
  await click(button('Route vorschlagen'))
  await click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Route vorschlagen' }))
  await screen.findByText('Routenvorschlag (1 Variante)')
  expect(page()).toMatchObject({ plannerActive: true, plannerPanelOpen: panelOpen, canPause: false })
  // The next visit starts with the panel as the user left it.
  expect(localStorage.getItem('skadia-planner-panel-visible')).toBe('true')

  await click(button('Übernehmen'))
  expect(page().sidebar.planner.waypoints).toHaveLength(2)
  expect(page().plannerPanelOpen).toBe(panelOpen)
  expect(page().canPause).toBe(true)
})
