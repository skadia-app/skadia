import { describe, expect, it } from 'vitest'
import type { StreamPoint } from '@/api/types'
import { buildChartData } from './chartData'

function footPodPower(...watts: (number | undefined)[]): number[] {
  const streams = watts.map((w, i) => ({
    time: new Date(Date.UTC(2026, 0, 1, 10, 0, i)).toISOString(),
    developer_fields: w === undefined ? {} : { Power: w },
  })) as StreamPoint[]
  return buildChartData(streams).strydPower
}

describe('cadence in the activity charts', () => {
  it('shows coasting as 0 and missing samples as a gap', () => {
    const streams = [85, 0, undefined].map((cadence, i) => ({
      time: new Date(Date.UTC(2026, 0, 1, 10, 0, i)).toISOString(),
      cadence,
    })) as StreamPoint[]
    expect(buildChartData(streams).cadence).toEqual([85, 0, NaN])
  })
})

describe('foot pod power in the activity charts', () => {
  it('keeps 0 W and drops placeholders', () => {
    expect(footPodPower(250, 0, 65535, undefined)).toEqual([250, 0, NaN, NaN])
  })

  it('shows nothing for a sensor without any reading above 0 W', () => {
    expect(footPodPower(0, 65535, 0)).toEqual([NaN, NaN, NaN])
  })

  it('is not shown a second time when it is the power of the activity', () => {
    const streams = [250.4, 260].map((w, i) => ({
      time: new Date(Date.UTC(2026, 0, 1, 10, 0, i)).toISOString(),
      power_w: Math.round(w),
      developer_fields: { Power: w },
    })) as unknown as StreamPoint[]
    expect(buildChartData(streams).strydPower).toEqual([NaN, NaN])
  })
})
