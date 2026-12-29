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
