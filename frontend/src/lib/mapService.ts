// Loads what a map service says about itself (its capabilities) directly in
// the browser and offers its layers as settings for a map layer.
import { type LoadProblem, loadLimited } from '@/lib/limitedLoad'
import { capabilitiesAddresses, serviceAddress } from '@/lib/mapServiceAddress'
import { type MapService, readable } from '@/lib/serviceCapabilities'
import { parseWmsCapabilities } from '@/lib/wmsCapabilities'
import { parseWmtsCapabilities } from '@/lib/wmtsCapabilities'

const MAX_BYTES = 10 * 1024 * 1024
/** Weather services with hundreds of layers take 15 seconds and more. */
const TIMEOUT_MS = 60_000
/** Most characters shown of an error message. */
const MAX_MESSAGE = 300

export type MapServiceProblem =
  | {
      kind:
        | LoadProblem
        | 'invalid_address'
        /** The answer does not describe a map service that is supported. */
        | 'no_service'
        | 'no_layers'
    }
  | { kind: 'refused'; status: number }
  /** The service answered with an error of its own. */
  | { kind: 'service_error'; message: string }

export type MapServiceResult = { service: MapService } | { problem: MapServiceProblem }

/** Signs at the start of a text that say how it is encoded. */
const BYTE_ORDER_MARKS = [
  ['ÿþ', 'utf-16le'],
  ['þÿ', 'utf-16be'],
  ['ï»¿', 'utf-8'],
]

/** Decodes XML in the character set that the answer or, without one, the document names. */
export function decodeXml(bytes: Uint8Array, contentType: string | null): string {
  const start = new TextDecoder('latin1').decode(bytes.subarray(0, 200))
  const charset =
    BYTE_ORDER_MARKS.find(([mark]) => start.startsWith(mark))?.[1] ??
    contentType?.match(/charset\s*=\s*["']?([^\s"';]+)/i)?.[1] ??
    start.match(/<\?xml[^>]*\sencoding\s*=\s*["']([^"']+)["']/i)?.[1]
  try {
    return new TextDecoder(charset ?? 'utf-8').decode(bytes)
  } catch {
    // A character set the browser does not know.
    return new TextDecoder().decode(bytes)
  }
}

/** Problems after which the other kind of service is asked for. Error pages often forbid access by browsers. */
const TRY_OTHER_KIND: readonly MapServiceProblem['kind'][] = [
  'refused',
  'no_service',
  'no_layers',
  'service_error',
  'unreachable',
]

/** Problems by how much they explain, when both kinds of service fail. */
const MOST_HELPFUL: readonly MapServiceProblem['kind'][] = [
  'too_large',
  'timeout',
  'service_error',
  'refused',
  'no_layers',
  'unreachable',
  'no_service',
]

/** Resolves to null when `signal` stops it. */
export async function loadMapService(entered: string, signal: AbortSignal): Promise<MapServiceResult | null> {
  const timeout = AbortSignal.timeout(TIMEOUT_MS)
  const problems: MapServiceProblem[] = []
  for (const address of capabilitiesAddresses(entered)) {
    const result = await loadCapabilities(address, entered, signal, timeout)
    if (result === null) return null
    if ('service' in result) return result
    problems.push(result.problem)
    if (!TRY_OTHER_KIND.includes(result.problem.kind)) break
  }
  problems.sort((a, b) => MOST_HELPFUL.indexOf(a.kind) - MOST_HELPFUL.indexOf(b.kind))
  return { problem: problems[0] ?? { kind: 'invalid_address' } }
}

async function loadCapabilities(
  address: string,
  entered: string,
  signal: AbortSignal,
  timeout: AbortSignal,
): Promise<MapServiceResult | null> {
  const loaded = await loadLimited(address, { signal, maxBytes: MAX_BYTES, timeout })
  if (loaded === null) return null
  if ('problem' in loaded) return { problem: { kind: loaded.problem } }
  const xml = decodeXml(loaded.bytes, loaded.contentType)
  const result = parseMapService(xml, entered)
  // Some services explain a refusal in their own words.
  const explained = 'problem' in result && result.problem.kind === 'service_error'
  return loaded.ok || explained ? result : { problem: { kind: 'refused', status: loaded.status } }
}

/** Reads the answer of the service at the entered address. */
export function parseMapService(xml: string, entered: string): MapServiceResult {
  const address = serviceAddress(entered)
  if (address === null) return { problem: { kind: 'invalid_address' } }
  const document = new DOMParser().parseFromString(xml.trimStart(), 'application/xml')
  // Some browsers keep the readable start of a broken document and add this element to it.
  if (document.querySelector('parsererror')) return { problem: { kind: 'no_service' } }
  const root = document.documentElement
  if (/^(?:ServiceExceptionReport|ExceptionReport)$/.test(root.localName)) {
    return { problem: { kind: 'service_error', message: readable(root.textContent ?? '', MAX_MESSAGE) } }
  }
  const service = parseWmsCapabilities(root, address) ?? parseWmtsCapabilities(root, address)
  if (service === null) return { problem: { kind: 'no_service' } }
  return service.layers.length > 0 ? { service } : { problem: { kind: 'no_layers' } }
}
