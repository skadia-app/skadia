import { render } from '@testing-library/react'
import { expect, it } from 'vitest'
import { RouteSketch } from '../RouteSketch'

it('projects separate paths together and preserves both endpoints', () => {
  const lines = [
    {
      coordinates: [
        [0, 0],
        [1, 1],
      ],
      color: 'red',
    },
    {
      coordinates: [
        [3, 1],
        [4, 2],
      ],
      color: 'blue',
    },
  ]
  const { container } = render(
    <RouteSketch lines={lines} width={100} height={60} padding={10} strokeWidth={2} endpoints />,
  )
  const paths = container.querySelectorAll('polyline')
  expect(Array.from(paths, p => p.getAttribute('points'))).toEqual(['10,50 30,30', '70,30 90,10'])
  expect(Array.from(container.querySelectorAll('circle'), p => p.getAttribute('cx'))).toEqual(['10', '90'])
})

it('centres standalone points and renders their names as text', () => {
  const { container } = render(
    <RouteSketch
      lines={[]}
      waypoints={[{ coordinates: [1, 2], name: '<tag>' }]}
      width={80}
      height={60}
      padding={5}
      strokeWidth={2}
    />,
  )
  expect(container.querySelector('circle')?.getAttribute('cx')).toBe('40')
  expect(container.querySelector('title')?.textContent).toBe('<tag>')
  expect(container.querySelector('tag')).toBeNull()
})

it('projects saved coordinates in the same world as the continuous preview, including across legs', () => {
  const line = (lngs: number[]) => ({ coordinates: lngs.map(lng => [lng, 0]), color: 'red' })
  const sketch = (lines: ReturnType<typeof line>[]) => (
    <RouteSketch lines={lines} width={110} height={60} padding={10} strokeWidth={2} endpoints />
  )
  const { container, rerender } = render(sketch([line([179, 181, 182])]))
  const preview = container.querySelector('polyline')?.getAttribute('points')
  const saved = line([179, -179, -178])
  rerender(sketch([saved]))
  expect(container.querySelector('polyline')?.getAttribute('points')).toBe(preview)
  expect(saved.coordinates[1][0]).toBe(-179)
  rerender(sketch([line([179, -179]), line([-179, -178])]))
  expect(Array.from(container.querySelectorAll('polyline'), p => p.getAttribute('points'))).toEqual([
    '10,50 70,50',
    '70,50 100,50',
  ])
})
