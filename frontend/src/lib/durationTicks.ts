const MINUTE = 60
const HOUR = 3600
const MINUTE_STEPS = [1, 2, 5, 10, 15].map(minutes => minutes * MINUTE)

/**
 * Ticks of a value axis in seconds: at whole minutes up to an hour, and otherwise at whole hours. So labels with one
 * of these units are exact. The chart itself would put the ticks at round numbers of seconds, which are odd times.
 */
export function durationTicks(maxSeconds: number, splits = 5) {
  const atLeast = maxSeconds / splits
  const magnitude = 10 ** Math.floor(Math.log10(Math.max(atLeast / HOUR, 1)))
  const hourSteps = [1, 2, 5, 10].map(n => n * magnitude * HOUR)
  const steps = maxSeconds > HOUR ? hourSteps : MINUTE_STEPS
  const interval = steps.find(step => step >= atLeast) ?? steps[steps.length - 1]
  return { interval, max: Math.max(1, Math.ceil(maxSeconds / interval)) * interval }
}
