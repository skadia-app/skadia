import { fireEvent, render, screen, within } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import type { ClosureOnRoute } from '@/hooks/routePlanner/routeClosures'
import type { RouteClosuresState } from '@/hooks/useRouteClosures'
import { i18n } from '@/i18n/i18n'
import { makeRouteClosure } from '@/test-utils/closureFixtures'
import { RouteClosureStrip } from './RouteClosureStrip'
import { useClosureStrip } from './useClosureStrip'

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'de', units: 'metric' }) }))

const session = Symbol('route')
const state = (more: Partial<RouteClosuresState> = {}): RouteClosuresState => ({
  closures: [],
  staleSince: null,
  neverLoaded: false,
  failed: false,
  retry: null,
  checking: false,
  checked: true,
  ...more,
})
const found = (id: number, more: Partial<ClosureOnRoute> = {}): ClosureOnRoute => ({
  closure: makeRouteClosure({ id, names: { de: `Steig ${id}` } }),
  soon: false,
  stretches: [{ fromM: 12_430, toM: 13_170, path: [] }],
  ...more,
})

const onOpen = vi.fn()
type Props = Partial<Parameters<typeof RouteClosureStrip>[0]>
/** Like the map page, which shows the strip in one of two places. */
function Page({ below, editSession = session, ...props }: Props & { below?: boolean; editSession?: symbol }) {
  const shown = props.state ?? state()
  const { announcement, ...kept } = useClosureStrip(shown.closures, editSession)
  const strip = <RouteClosureStrip state={shown} hasGaps={false} compact={false} onOpen={onOpen} {...kept} {...props} />
  return (
    <>
      <main>{!below && strip}</main>
      <div role="status">{announcement}</div>
      {below && strip}
    </>
  )
}
const strip = (props: Parameters<typeof Page>[0]) => <Page {...props} />
const rows = () => screen.queryAllByRole('listitem').map(row => row.textContent)

beforeEach(async () => {
  onOpen.mockReset()
  await i18n.changeLanguage('de')
})

it('names the closure, its period and its place, and opens it', () => {
  const closure = found(1)
  render(strip({ state: state({ closures: [closure] }) }))
  expect(rows()).toEqual(['Steig 11. Jan. 2030 – 31. Jan. 2030 · km 12,4 bis 13,2'])
  fireEvent.click(screen.getByRole('button', { name: /Steig 1/ }))
  expect(onOpen).toHaveBeenCalledExactlyOnceWith(closure)
})

it('says who is concerned, that the end is open, and that it closes the route again further on', () => {
  const closure = makeRouteClosure({
    activities: ['cycling'],
    end_provisional: true,
    day_from: '08:00',
    day_until: '18:00',
  })
  const [stretch] = found(1).stretches
  const place = { fromM: 5000, toM: 5000, path: [] }
  render(strip({ state: state({ closures: [found(1, { closure, stretches: [place, stretch, stretch] })] }) }))
  expect(rows()[0]).toContain(
    'ab 1. Jan. 2030, Ende offen, täglich 08:00–18:00 · nur Radfahren · bei km 5,0 und 2 weitere Stellen',
  )
})

it('starts with the first day of a closure that comes soon', () => {
  render(strip({ state: state({ closures: [found(1, { soon: true })] }) }))
  expect(rows()[0]).toMatch(/^ab 1\. Jan\. 2030Steig 1/)
})

it('shows the text of the source as text', () => {
  const closure = makeRouteClosure({ names: { it: '<img src=x onerror=alert(1)>' } })
  const { container } = render(strip({ state: state({ closures: [found(1, { closure })] }) }))
  expect(screen.getByText('<img src=x onerror=alert(1)>').lang).toBe('it')
  expect(container.querySelector('img')).toBeNull()
})

it.each([
  [false, 3],
  [true, 1],
])('shows the first closures and the others on request (phone: %s)', (compact, count) => {
  const closures = [1, 2, 3, 4].map(id => found(id))
  const view = render(strip({ compact, state: state({ closures }) }))
  expect(rows()).toHaveLength(count)
  fireEvent.click(screen.getByRole('button', { name: 'Alle 4 anzeigen' }))
  expect(rows()).toHaveLength(4)
  fireEvent.click(screen.getByRole('button', { name: 'Weniger anzeigen' }))
  expect(rows()).toHaveLength(count)

  // Another route starts with the short list.
  fireEvent.click(screen.getByRole('button', { name: 'Alle 4 anzeigen' }))
  view.rerender(strip({ compact, state: state({ closures }), editSession: Symbol('other') }))
  expect(rows()).toHaveLength(count)
})

it('never says that a route is free', () => {
  render(strip({}))
  expect(screen.queryByRole('region')).toBeNull()
  expect(screen.getByRole('status').textContent).toBe('')
})

it.each([
  ['old notices', { state: state({ staleSince: '2030-01-05T10:00:00Z' }) }, /^Sperrungen veraltet, letzter Stand: /],
  ['no notices yet', { state: state({ neverLoaded: true }) }, 'Noch keine Sperrungen abgerufen'],
  ['missing legs', { hasGaps: true }, 'Nur der berechnete Teil ist auf Sperrungen geprüft'],
  [
    'a refused route',
    { state: state({ failed: true, checked: false }) },
    'Sperrungen auf dieser Strecke nicht geprüft',
  ],
])('says what is not certain: %s', (_, props, text) => {
  render(strip(props))
  expect(within(screen.getByRole('region')).getByText(text)).toBeTruthy()
  expect(screen.queryByRole('button')).toBeNull()
})

it('offers to check again after a failure', () => {
  const retry = vi.fn()
  // Without a result nothing is known about the calculated part either.
  render(strip({ hasGaps: true, state: state({ failed: true, checked: false, retry }) }))
  expect(screen.queryByText(/Nur der berechnete Teil/)).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: 'Erneut versuchen' }))
  expect(retry).toHaveBeenCalledOnce()
})

it('keeps the open list and announces nothing again when it moves to another place', () => {
  const closures = [1, 2].map(id => found(id))
  const view = render(strip({ compact: true, state: state({ closures }) }))
  fireEvent.click(screen.getByRole('button', { name: 'Alle 2 anzeigen' }))
  view.rerender(strip({ compact: true, state: state({ closures: [found(1), found(2), found(3)] }) }))
  view.rerender(strip({ compact: true, below: true, state: state({ closures: [found(1), found(2), found(3)] }) }))
  expect(rows()).toHaveLength(3)
  expect(screen.getByRole('status').textContent).toBe('Sperrung auf der Route: Steig 3')
})

it('announces only the closures that are new on the route', () => {
  const announced = () => screen.getByRole('status').textContent
  const view = render(strip({ state: state({ closures: [found(1)] }) }))
  expect(announced()).toBe('Sperrung auf der Route: Steig 1')
  view.rerender(strip({ state: state({ closures: [found(1), found(2), found(3)] }) }))
  expect(announced()).toBe('2 Sperrungen auf der Route: Steig 2, Steig 3')
  view.rerender(strip({ state: state({ closures: [found(2)] }) }))
  expect(announced()).toBe('2 Sperrungen auf der Route: Steig 2, Steig 3')
  view.rerender(strip({ state: state({ closures: [found(2)] }), editSession: Symbol('other') }))
  expect(announced()).toBe('Sperrung auf der Route: Steig 2')
  view.rerender(strip({}))
  expect(announced()).toBe('')
  view.rerender(strip({ state: state({ closures: [found(2)] }) }))
  expect(announced()).toBe('Sperrung auf der Route: Steig 2')
})
