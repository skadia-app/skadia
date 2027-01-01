import { describe, expect, it } from 'vitest'
import type { PulsePoint } from '@/api/activities'
import { pulseView } from './pulseView'

const size = { width: 1000, height: 300 }

describe('pulseView', () => {
  it('draws nothing over a gap and a single value as a point', () => {
    const pulse: PulsePoint[][] = [
      [
        [0, 90],
        [600, 140],
      ],
      [[1200, 120]],
      [
        [1800, 130],
        [3600, 100],
      ],
    ]
    const view = pulseView(pulse, size)!
    expect(view.line.match(/M/g)).toHaveLength(2)
    expect(view.dots).toEqual([[view.x(1200), view.y(120)]])
    expect(view.x(3600)).toBe(size.width)
    expect(view.y(140)).toBeLessThan(view.y(90))
    expect(view.minutes).toEqual([10, 20, 30, 40, 50])
  })

  it('stays calm for a steady heart rate', () => {
    const view = pulseView([[[0, 100] as const, [600, 104] as const]], size)!
    expect(view.y(100) - view.y(104)).toBeLessThan(30)
  })

  it('has no view without values or before it is laid out', () => {
    expect(pulseView([], size)).toBeNull()
    expect(pulseView([[[0, 90]]], size)).toBeNull()
    expect(pulseView([[[0, 90] as const, [600, 99] as const]], { width: 0, height: 0 })).toBeNull()
  })
})
