import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { StrictMode } from 'react'
import { afterEach, expect, it, vi } from 'vitest'
import { drawingView, ground, project } from '../projection'
import { links } from '../outline'
import { circlePoint } from '../selection'
import { PassageEditor, type PassageControl } from './PassageEditor'
import { conflicts, controlCircle, validSequence } from './controls'
import { drawingFixture } from './drawingFixture'

vi.mock('@/lib/maplibre', () => ({}))
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'de', units: 'metric' }) }))

afterEach(() => {
  cleanup()
  document.body.replaceChildren()
})

function setup(initial: PassageControl[] = []) {
  const fixture = drawingFixture()
  Object.assign(fixture.camera, { lng: 0, lat: 0, zoom: 17 })
  const commit = vi.fn<(points: PassageControl[]) => void>()
  const draft = vi.fn()
  const element = (onCommit = commit) => (
    <StrictMode>
      <PassageEditor map={fixture.map} initialControls={initial} onCommit={onCommit} onDraftChange={draft} />
    </StrictMode>
  )
  const root = render(element())
  const latest = () => commit.mock.calls.at(-1)![0]
  return { ...fixture, commit, draft, latest, root, element }
}

const button = (name: string | RegExp) => screen.getByRole('button', { name })
const click = (name: string | RegExp) => fireEvent.click(button(name))
const radius = (point: string) => screen.getByRole('spinbutton', { name: 'Radius von ' + point + ' in Metern' })

it('allows navigation while placing A and B, confirms only taps and releases map bindings', () => {
  const t = setup()
  expect(t.map.doubleClickZoom.isEnabled()).toBe(false)
  expect(t.down(100, 300)).not.toHaveBeenCalled()
  t.move(200, 300)
  t.up(100, 300)
  const a = t.finger(200, 300),
    b = t.finger(500, 300),
    c = t.finger(300, 300, 2)
  t.touch(a)
  t.touch(a, c)
  t.lift(a)
  t.lift(c)
  expect(t.draft).toHaveBeenLastCalledWith(false)
  t.touch(a)
  t.lift(a)
  expect(t.draft).toHaveBeenLastCalledWith(true)
  expect(t.commit).not.toHaveBeenCalled()
  expect(t.key('Escape')).toBe(false)
  expect(t.key('Escape')).toBe(true)
  t.touch(a)
  t.lift(a)
  t.touch(b)
  t.lift(b)
  expect(t.latest().map(p => p.radiusM)).toEqual([30, 30])
  expect(t.map.doubleClickZoom.isEnabled()).toBe(true)
  expect(t.draft).toHaveBeenLastCalledWith(false)
  expect(t.down(350, 350)).not.toHaveBeenCalled()
  Object.assign(t.camera, { pitch: 40, width: 530, bearing: 50 })
  t.emit('resize')
  t.emit('move')
  expect(t.commit).toHaveBeenCalledTimes(1)
  expect(t.fitBounds).not.toHaveBeenCalled()
  click('Zwischenpunkt hinzufügen')
  t.down(310, 200)
  t.root.unmount()
  expect(t.draft).toHaveBeenLastCalledWith(false)
  t.up(310, 200)
  expect(t.map.doubleClickZoom.isEnabled()).toBe(true)
  expect(t.canvas.style.cursor).toBe('help')
  expect(t.container.children).toHaveLength(1)
  for (const set of t.listeners.values()) expect(set.size).toBe(0)
  expect(t.commit).toHaveBeenCalledTimes(1)
})

it('keeps invalid drops editable, cancels to the last sequence and resizes only on release', () => {
  const t = setup()
  t.tap(200, 300)
  t.tap(500, 300)
  const original = t.latest()
  expect(t.down(202, 301)).toHaveBeenCalled()
  t.move(490, 300)
  t.up(502, 301)
  expect(screen.getByRole('alert')).toHaveTextContent('A, B')
  for (const point of ['A', 'B']) expect(radius(point)).toHaveAttribute('aria-invalid', 'true')
  expect(t.commit).toHaveBeenCalledTimes(1)
  expect(t.draft).toHaveBeenLastCalledWith(true)
  expect(t.key('Escape')).toBe(false)
  expect(t.key('Escape')).toBe(true)
  expect(t.draft).toHaveBeenLastCalledWith(false)
  expect(t.down(202, 301)).toHaveBeenCalled()
  t.up(252, 351)
  const moved = t.latest()[0]
  expect(moved.radiusM).toBe(30)
  expect(t.latest()[1]).toEqual(original[1])
  const pixel = project(drawingView(t.map), ground(moved.center))!
  expect(pixel.x).toBeCloseTo(250)
  expect(pixel.y).toBeCloseTo(350)
  const edge = project(drawingView(t.map), ground(circlePoint({ kind: 'circle', ...moved }, Math.PI / 2)))!
  expect(t.down(edge.x, edge.y)).toHaveBeenCalled()
  t.move(edge.x + 15, edge.y)
  expect(t.commit).toHaveBeenCalledTimes(2)
  t.up(edge.x + 25, edge.y)
  expect(t.latest()[0].center).toEqual(moved.center)
  expect(t.latest()[0].radiusM).toBe(45)
})

it('supports keyboard placement, conflict repair and handle replacement without remounting', () => {
  const t = setup()
  click('Kartenmitte verwenden')
  expect(t.canvas).toHaveFocus()
  t.key('Enter', true)
  expect(t.commit).not.toHaveBeenCalled()
  t.key('Enter')
  expect(screen.getByRole('alert')).toHaveTextContent('A, B')
  click('B verschieben')
  expect(t.key('ArrowRight')).toBe(true)
  t.camera.lng = 0.002
  t.emit('move')
  expect(t.key('Enter')).toBe(false)
  expect(t.latest()[1].center[0]).toBeCloseTo(0.002)
  expect(t.commit).toHaveBeenCalledTimes(1)
  click(/^Punkte/)
  click('Radius von B auf der Karte ändern')
  t.camera.lng = 0.003
  t.emit('move')
  const updated = vi.fn()
  t.root.rerender(t.element(updated))
  t.key('Enter')
  expect(updated.mock.calls[0][0][1].radiusM).toBe(111)
  expect(t.commit).toHaveBeenCalledTimes(1)
})

it('rejects invalid radii, previews conflicts and accepts both inclusive limits', () => {
  const t = setup([
    { center: [0, 0], radiusM: 30 },
    { center: [0.02, 0], radiusM: 30 },
  ])
  click(/^Punkte/)
  const field = radius('A')
  const type = (value: string) => fireEvent.change(field, { target: { value } })
  for (const v of ['', '0', '5001']) {
    type(v)
    fireEvent.keyDown(field, { key: 'Enter' })
    expect(t.draft).toHaveBeenLastCalledWith(true)
    expect(button('Radius übernehmen')).toBeDisabled()
  }
  expect(fireEvent.keyDown(field, { key: 'Escape' })).toBe(false)
  expect(field).toHaveValue(30)
  type('5000')
  expect(screen.getByRole('alert')).toHaveTextContent('A, B')
  t.emit('move')
  expect(screen.getByRole('alert')).toHaveTextContent('A, B')
  click('Radius übernehmen')
  expect(t.commit).not.toHaveBeenCalled()
  click('B verschieben')
  t.camera.lng = 0.1
  t.emit('move')
  t.key('Enter')
  expect(t.latest().map(p => p.radiusM)).toEqual([5000, 30])
  fireEvent.change(radius('B'), { target: { value: '1' } })
  fireEvent.keyDown(radius('B'), { key: 'Enter' })
  expect(t.latest().map(p => p.radiusM)).toEqual([5000, 1])
})

it('inserts before B, reorders only intermediate points and clears explicitly', () => {
  const t = setup()
  t.tap(100, 300)
  t.tap(700, 300)
  const [a, b] = t.latest()
  click('Zwischenpunkt hinzufügen')
  t.tap(300, 200)
  const x = t.latest()[1]
  click('Zwischenpunkt hinzufügen')
  t.tap(500, 100)
  const y = t.latest()[2]
  expect(t.latest()).toEqual([a, x, y, b])
  click(/^Punkte/)
  expect(button('Punkt 1 nach oben verschieben')).toBeDisabled()
  expect(button('Punkt 2 nach unten verschieben')).toBeDisabled()
  click('Punkt 2 nach oben verschieben')
  expect(t.latest()).toEqual([a, y, x, b])
  click('Zwischenpunkt 1 entfernen')
  expect(t.latest()).toEqual([a, x, b])
  click('Alle Punkte entfernen')
  expect(t.latest()).toEqual([])
  expect(t.draft).toHaveBeenLastCalledWith(false)
})

it('keeps keyboard focus in the list when removing intermediate points', async () => {
  const user = userEvent.setup()
  const points = Array.from({ length: 5 }, (_, i): PassageControl => ({ center: [i + 1, 0], radiusM: 30 + i }))
  const t = setup(points)
  click(/^Punkte/)
  const next = button('Zwischenpunkt 2 entfernen')
  button('Zwischenpunkt 1 entfernen').focus()
  await user.keyboard('{Enter}')
  expect(next).toHaveFocus()
  expect(t.latest()[1]).toEqual(points[2])
  button('Zwischenpunkt 2 entfernen').focus()
  await user.keyboard('{Enter}')
  expect(next).toHaveFocus()
  await user.keyboard('{Enter}')
  expect(radius('B')).toHaveFocus()
  expect(t.latest()).toEqual([points[0], points[4]])
})

it('does not focus a radius field after a pointer move to the end of the list', async () => {
  const user = userEvent.setup()
  const points = Array.from({ length: 4 }, (_, i): PassageControl => ({ center: [i + 1, 0], radiusM: 30 + i }))
  const t = setup(points)
  click(/^Punkte/)
  await user.click(button('Punkt 1 nach unten verschieben'))
  expect(t.latest()[2]).toEqual(points[1])
  expect(radius('2')).not.toHaveFocus()
})

it('keeps keyboard focus on the same intermediate point through repeated moves', async () => {
  const user = userEvent.setup()
  const points = Array.from({ length: 5 }, (_, i): PassageControl => ({ center: [i + 1, 0], radiusM: 30 + i }))
  const t = setup(points)
  click(/^Punkte/)
  const up = button('Punkt 3 nach oben verschieben')
  up.focus()
  await user.keyboard('{Enter}')
  expect(button('Punkt 2 nach oben verschieben')).toHaveFocus()
  expect(t.latest()[2]).toEqual(points[3])
  await user.keyboard('{Enter}')
  expect(radius('1')).toHaveFocus()
  expect(t.latest()[1]).toEqual(points[3])
  button('Punkt 1 nach unten verschieben').focus()
  await user.keyboard('{Enter}')
  expect(button('Punkt 2 nach unten verschieben')).toHaveFocus()
  expect(t.latest()[2]).toEqual(points[3])
  await user.keyboard('{Enter}')
  expect(radius('3')).toHaveFocus()
  expect(t.latest()).toEqual(points)
})

it('enforces the control limit, including both endpoints', () => {
  const points = Array.from({ length: 19 }, (_, i): PassageControl => ({ center: [i + 1, 0], radiusM: 30 }))
  const t = setup(points)
  expect(t.commit).not.toHaveBeenCalled()
  click('Zwischenpunkt hinzufügen')
  t.tap(400, 300)
  expect(t.latest()).toHaveLength(20)
  expect(button('Zwischenpunkt hinzufügen')).toBeDisabled()
  t.tap(200, 300)
  expect(t.commit).toHaveBeenCalledTimes(1)
  const tooMany: PassageControl[] = [...t.latest(), { center: [30, 0], radiusM: 30 }]
  expect(validSequence(tooMany.map(controlCircle))).toBe(false)
})

it('marks nonadjacent touching circles and draws only the short open links across the date line', () => {
  const a = controlCircle({ center: [179.9999, 40], radiusM: 30 })
  const b = controlCircle({ center: [-179.9, 40], radiusM: 10 })
  const edge = circlePoint({ ...a.area, radiusM: 60 }, Math.PI / 2)
  const c = controlCircle({ center: [edge[0] - 360, edge[1]], radiusM: 30 })
  expect(conflicts([a, b, c])).toEqual(new Set([0, 2]))
  const t = drawingFixture()
  Object.assign(t.camera, { lng: 180, lat: 40 })
  const segments = links(drawingView(t.map), [a.area.center, b.area.center, c.area.center])
  expect(segments).toHaveLength(2)
  for (const [p, q] of segments) expect(Math.abs(p.x - q.x)).toBeLessThan(40)
})

it('restores a drag interrupted by a pinch, then moves tiny circles without changing their radii', () => {
  const t = setup([
    { center: [0, 0], radiusM: 1 },
    { center: [0.002, 0], radiusM: 1 },
  ])
  const finger = t.finger(400, 300)
  const moved = t.finger(450, 330)
  const other = t.finger(500, 350, 2)
  expect(t.touch(finger)).toHaveBeenCalled()
  fireEvent.touchMove(t.canvas, { touches: [moved] })
  expect(t.draft).toHaveBeenLastCalledWith(true)
  expect(t.touch(moved, other)).not.toHaveBeenCalled()
  t.lift(other)
  t.lift(moved)
  expect(t.draft).toHaveBeenLastCalledWith(false)
  expect(t.commit).not.toHaveBeenCalled()
  expect(t.touch(finger)).toHaveBeenCalled()
  t.lift(moved)
  expect(t.latest()[0].radiusM).toBe(1)
  expect(t.latest()[0].center[0]).toBeGreaterThan(0)
})

it('rejects sky taps and leaves Escape to the open modal', () => {
  const t = setup()
  t.camera.pitch = 80
  t.emit('move')
  t.tap(400, 5)
  expect(screen.getByRole('alert')).toHaveTextContent('Horizont')
  const modal = document.createElement('div')
  modal.setAttribute('aria-modal', 'true')
  document.body.append(modal)
  expect(t.key('Escape')).toBe(true)
  t.tap(400, 300)
  modal.remove()
  expect(t.key('Escape')).toBe(false)
  t.tap(600, 300)
  expect(t.commit).not.toHaveBeenCalled()
})
