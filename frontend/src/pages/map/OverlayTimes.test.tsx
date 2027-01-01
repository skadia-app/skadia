import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import type { MapLayer } from '@/api/mapLayers'
import { OverlayTimes } from './OverlayTimes'

const layer = (id: number, name: string) =>
  ({
    id,
    key: name,
    scope: 'instance',
    name,
    time_mode: 'wms',
    url_template: 'https://maps.example.org/wms?TIME={time}',
  }) as MapLayer
const RAIN = layer(1, 'Regen')
const SNOW = layer(2, 'Schnee')

beforeEach(() => void vi.stubGlobal('fetch', async () => new Response('', { status: 503 })))
afterEach(() => void vi.unstubAllGlobals())

it('unfolds one overlay at a time, and none that was switched off meanwhile', () => {
  const props = {
    current: {},
    displayed: {},
    times: {},
    onSetTime: () => {},
    slow: [],
    inView: {},
    incomplete: [],
    outdated: {},
    uncovered: [],
  }
  const wrapper = ({ children }: { children: React.ReactNode }) => (
    <QueryClientProvider client={new QueryClient()}>{children}</QueryClientProvider>
  )
  const { rerender } = render(<OverlayTimes {...props} layers={[RAIN, SNOW]} />, { wrapper })
  const button = (name: string) => screen.getByRole('button', { name: `${name} Aktuell` })
  const isOpen = (name: string) => button(name).getAttribute('aria-expanded') === 'true'
  fireEvent.click(button('Regen'))
  expect([isOpen('Regen'), isOpen('Schnee')]).toEqual([true, false])
  fireEvent.click(button('Schnee'))
  expect([isOpen('Regen'), isOpen('Schnee')]).toEqual([false, true])
  rerender(<OverlayTimes {...props} layers={[RAIN]} />)
  rerender(<OverlayTimes {...props} layers={[RAIN, SNOW]} />)
  expect([isOpen('Regen'), isOpen('Schnee')]).toEqual([false, false])
})
