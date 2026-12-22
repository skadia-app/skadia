import type { StreamPoint } from '@/api/types'
import { sportTraits } from '@/lib/sportTaxonomy'

/** Whether a sport is powered by pedals under the feet: rides, also on a machine, but no handbikes. */
export function isPedalled(sportType: string, subType: string | null = null): boolean {
  const traits = sportTraits(sportType, subType)
  return !!traits?.movementFamilies.includes('pedal') && !traits.equipmentFamilies.includes('wheelchair')
}

/**
 * Average power of the samples above 0 W: how hard someone pedalled, without
 * coasting. Null for a recording without coasting (0 W), where the average
 * power already says that. Several entries of one time are one sample.
 */
export function meanPedallingPower(streams: readonly StreamPoint[]): number | null {
  let sum = 0
  let count = 0
  let coasted = false
  let lastTime: string | undefined
  for (const { time, power_w: watts } of streams) {
    if (watts == null) continue
    if (watts <= 0) {
      coasted = true
      continue
    }
    if (time === lastTime) continue
    sum += watts
    count++
    lastTime = time
  }
  return coasted && count > 0 ? sum / count : null
}
