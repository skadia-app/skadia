import { loadLimited } from '../limitedLoad'
import type { TimeStep } from '../wmsTime'

export const RADAR_STORE = 'https://s3.r1.cloud.eumetsat.int/openradar-24h/'
const DAY = 86_400_000

function prefix(at: number) {
  const day = new Date(at).toISOString().slice(0, 10)
  return day.replaceAll('-', '/') + '/OPERA/COMP/OPERA@' + day.replaceAll('-', '') + 'T'
}

/** Only an actual reflectivity key can be used as an image address. */
export function radarTime(value: string): TimeStep | null {
  const match = /@(\d{4})(\d\d)(\d\d)T([01]\d|2[0-3])([0-5][05])@/.exec(value)
  if (!match) return null
  const [, year, month, day, hour, minute] = match
  const at = Date.UTC(+year, +month - 1, +day, +hour, +minute)
  if (value !== [prefix(at) + hour + minute, '0', 'DBZH.tiff'].join('@')) return null
  return { value, at, precision: 'time' }
}

export function readPage(xml: string) {
  const root = new DOMParser().parseFromString(xml, 'application/xml').documentElement
  const more = root.querySelector('IsTruncated')?.textContent
  const token = root.querySelector('NextContinuationToken')?.textContent
  if (root.localName !== 'ListBucketResult' || (more !== 'false' && (more !== 'true' || !token))) {
    throw new Error('Invalid radar listing')
  }
  const keys = Array.from(root.querySelectorAll('Contents > Key'), key => key.textContent ?? '')
  return { keys, next: more === 'true' ? token : null }
}

async function listDay(start: number, end: number, signal: AbortSignal) {
  const day = prefix(start)
  const from = day + new Date(start).toISOString().slice(11, 16).replace(':', '')
  const params = new URLSearchParams({ 'list-type': '2', prefix: day, 'start-after': from })
  const times = new Map<number, TimeStep>()
  // A full day includes other products. Bound even a broken pagination loop.
  const timeout = AbortSignal.timeout(15_000)
  for (let page = 0; page < 12; page++) {
    const result = await loadLimited(RADAR_STORE + '?' + params, { signal, timeout, maxBytes: 1024 * 1024 })
    signal.throwIfAborted()
    if (!result || 'problem' in result || !result.ok) throw new Error('Radar listing unavailable')
    const { keys, next } = readPage(new TextDecoder().decode(result.bytes))
    for (const key of keys) {
      const time = radarTime(key)
      if (time && key.startsWith(day) && time.at >= start && time.at <= end) times.set(time.at, time)
    }
    if (!next) return [...times.values()]
    params.delete('start-after')
    params.set('continuation-token', next)
  }
  throw new Error('Too many radar pages')
}

/** Newest first. Widen a current-only lookup only if the recent interval is empty. */
export async function radarTimes(signal: AbortSignal, latestOnly = false, now = Date.now()): Promise<TimeStep[]> {
  const midnight = Math.floor(now / DAY) * DAY
  const times: TimeStep[] = []
  let end = now
  for (const span of latestOnly ? [1_800_000, DAY] : [DAY]) {
    const start = now - span
    if (end >= midnight) times.push(...(await listDay(Math.max(start, midnight), end, signal)))
    if (start < midnight && (!latestOnly || !times.length)) {
      times.push(...(await listDay(start, Math.min(end, midnight - 1), signal)))
    }
    times.sort((a, b) => b.at - a.at)
    if (times.length) return latestOnly ? times.slice(0, 1) : times
    end = start - 1
  }
  return []
}
