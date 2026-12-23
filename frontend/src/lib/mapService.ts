// Loads what a map service says about itself (its capabilities) directly in
// the browser and offers its layers as settings for a map layer.
import { addressText, requestParameter, serviceAddress } from '@/lib/mapServiceAddress'
import { type MapService, readable } from '@/lib/serviceCapabilities'
import { addParameters } from '@/lib/wmsAddress'
import { parseWmsCapabilities } from '@/lib/wmsCapabilities'

const MAX_BYTES = 10 * 1024 * 1024
const TIMEOUT_MS = 20_000
/** Most characters shown of an error message. */
const MAX_MESSAGE = 300

export type MapServiceProblem =
  | {
      kind:
        | 'invalid_address'
        /** No answer, or one the browser must not read. */
        | 'unreachable'
        | 'timeout'
        | 'too_large'
        /** The answer does not describe a map service that is supported. */
        | 'no_service'
        | 'no_layers'
    }
  | { kind: 'refused'; status: number }
  /** The service answered with an error of its own. */
  | { kind: 'service_error'; message: string }

export type MapServiceResult = { service: MapService } | { problem: MapServiceProblem }

function capabilitiesAddress(entered: string): string | null {
  const address = serviceAddress(entered)
  if (address === null) return null
  // A version in the address was chosen on purpose; without one the service names its latest.
  const version = requestParameter(entered, 'version')
  return addParameters(addressText(address), ['SERVICE=WMS', ...(version ? [version] : []), 'REQUEST=GetCapabilities'])
}

/** Reads an answer up to the limit, null when it is larger. */
async function readLimited(response: Response): Promise<Uint8Array<ArrayBuffer> | null> {
  if (Number(response.headers.get('content-length')) > MAX_BYTES) {
    await response.body?.cancel()
    return null
  }
  const reader = response.body?.getReader()
  const chunks: Uint8Array<ArrayBuffer>[] = []
  let size = 0
  while (reader) {
    const { done, value } = await reader.read()
    if (done) break
    size += value.length
    if (size > MAX_BYTES) {
      await reader.cancel()
      return null
    }
    chunks.push(value)
  }
  return new Uint8Array(await new Blob(chunks).arrayBuffer())
}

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

/** Resolves to null when `signal` stops it. */
export async function loadMapService(entered: string, signal: AbortSignal): Promise<MapServiceResult | null> {
  const address = capabilitiesAddress(entered)
  if (address === null) return { problem: { kind: 'invalid_address' } }
  const timeout = AbortSignal.timeout(TIMEOUT_MS)
  let status: number
  let xml: string
  try {
    const response = await fetch(address, {
      mode: 'cors',
      credentials: 'omit',
      signal: AbortSignal.any([signal, timeout]),
    })
    status = response.ok ? 200 : response.status
    const bytes = await readLimited(response)
    if (bytes === null) return { problem: { kind: 'too_large' } }
    xml = decodeXml(bytes, response.headers.get('content-type'))
  } catch {
    if (signal.aborted) return null
    return { problem: { kind: timeout.aborted ? 'timeout' : 'unreachable' } }
  }
  if (signal.aborted) return null
  const result = parseMapService(xml, entered)
  // Some services explain a refusal in their own words.
  const explained = 'problem' in result && result.problem.kind === 'service_error'
  return status === 200 || explained ? result : { problem: { kind: 'refused', status } }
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
  const service = parseWmsCapabilities(root, address)
  if (service === null) return { problem: { kind: 'no_service' } }
  return service.layers.length > 0 ? { service } : { problem: { kind: 'no_layers' } }
}
