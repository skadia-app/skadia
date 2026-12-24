import { expect, it } from 'vitest'
import { formatPace100m, formatPace500m } from './sportFieldLabels'

it('rounds the pace of swimming and rowing to whole seconds', () => {
  expect(formatPace100m(100 / 119.7)).toBe('2:00 min/100m')
  expect(formatPace100m(100 / 95.6)).toBe('1:36 min/100m')
  expect(formatPace500m(500 / 119.7)).toBe('2:00 min/500m')
  expect(formatPace500m(0)).toBe('—')
})
