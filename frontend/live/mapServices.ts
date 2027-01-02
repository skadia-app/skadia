// Asks map services the way a browser does.
import { vi } from 'vitest'
import type { MapLayer } from '@/api/mapLayers'
import { loadMapService } from '@/lib/mapService'
import type { MapService } from '@/lib/serviceCapabilities'
import { fillTileTemplate, type TileCoordinate } from '@/lib/tileTemplate'

export const HTTPS_PAGE = 'https://skadia.example'

export const load = globalThis.fetch

/** Loads for a page of the given origin. Node itself does not check whether the page may read the answer. */
export async function loadFor(origin: string, address: string, init?: RequestInit): Promise<Response> {
  const headers = new Headers(init?.headers)
  headers.set('Origin', origin)
  const response = await load(address, { ...init, headers })
  const allowed = response.headers.get('Access-Control-Allow-Origin')
  if (allowed !== '*' && allowed !== origin) {
    throw new TypeError(`${address}: HTTP ${response.status}, readable for ${allowed ?? 'no other origin'}`)
  }
  return response
}

/** Makes the code of the app load like a page opened with HTTPS. */
export const loadAsBrowser = () => {
  vi.stubGlobal('fetch', (address: string, init?: RequestInit) => loadFor(HTTPS_PAGE, address, init))
}

const described = new Map<string, Promise<MapService>>()

/** What a service says about itself, loaded once for all its templates. */
export function describedBy(address: string): Promise<MapService> {
  const known = described.get(address)
  if (known) return known
  const loading = loadMapService(address, new AbortController().signal).then(result => {
    if (result && 'service' in result) return result.service
    // The next try asks again.
    described.delete(address)
    throw new Error(`${address}: ${JSON.stringify(result?.problem)}`)
  })
  described.set(address, loading)
  return loading
}

const startsWith = (image: Buffer, ...bytes: number[]) => image.subarray(0, bytes.length).equals(Buffer.from(bytes))
const isImage = (answer: Buffer) => startsWith(answer, 0x89, 0x50, 0x4e, 0x47) || startsWith(answer, 0xff, 0xd8, 0xff)

/** The image a page gets for a tile. */
export async function imageOf(
  { url_template, tile_size }: Required<Pick<MapLayer, 'tile_size'>> & { url_template: string },
  tile: TileCoordinate,
  origin = HTTPS_PAGE,
): Promise<Buffer> {
  const address = fillTileTemplate(url_template, tile, tile_size)!
  const response = await loadFor(origin, address)
  const answer = Buffer.from(await response.arrayBuffer())
  if (!response.ok || !isImage(answer)) {
    throw new Error(`${address}: HTTP ${response.status}, ${answer.length} bytes that are no image`)
  }
  return answer
}

export async function json<T>(address: string): Promise<T> {
  const response = await load(address)
  if (!response.ok) throw new Error(`${address}: HTTP ${response.status}`)
  return (await response.json()) as T
}

/** Only letters and digits, so that a new layout of a page does not count as a new text. */
export const wording = (text: string) => text.normalize('NFC').replace(/[^\p{L}\p{N}]/gu, '')

export async function htmlOf(address: string): Promise<Document> {
  const response = await load(address)
  if (!response.ok) throw new Error(`${address}: HTTP ${response.status}`)
  return new DOMParser().parseFromString(await response.text(), 'text/html')
}

/** The wording of a web page. */
async function pageText(address: string): Promise<string> {
  const { body } = await htmlOf(address)
  for (const element of body.querySelectorAll('script, style')) element.remove()
  return wording(body.textContent ?? '')
}

/** Enough letters to find the place on a page. */
const ANCHOR = 30

/**
 * The wording of a web page from the first to the last words of `text`, also when
 * something was added or changed between them. The whole page when they are gone.
 */
export async function passageOf(address: string, text: string): Promise<string> {
  const page = await pageText(address)
  const start = page.indexOf(wording(text).slice(0, ANCHOR))
  const last = wording(text).slice(-ANCHOR)
  const end = page.indexOf(last, start)
  return start < 0 || end < 0 ? page : page.slice(start, end + last.length)
}
