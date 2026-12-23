// The address of a map service, apart from the parameters of a single request.
import { translateTileTemplate } from '@/lib/tileTemplate'

/** What a request consists of. Everything else belongs to the address of the service. */
const REQUEST_PARAMETERS = new Set([
  'service',
  'version',
  'wmtver',
  'request',
  'layers',
  'styles',
  'crs',
  'srs',
  'bbox',
  'width',
  'height',
  'format',
  'transparent',
  'bgcolor',
  'exceptions',
  'time',
  'elevation',
  'updatesequence',
  // Of requests for the values at one place and for own styles.
  'query_layers',
  'info_format',
  'feature_count',
  'i',
  'j',
  'x',
  'y',
  'sld',
  'sld_body',
])

/** The parts of a query between the `&`, written as they were entered. */
const queryParts = (url: URL): string[] => url.search.slice(1).split('&').filter(Boolean)

/** Name of a part in lower case, because services do not distinguish case. */
const partName = (part: string): string => [...new URLSearchParams(part).keys()][0]?.toLowerCase() ?? ''

function webAddress(entered: string, base?: string): URL | null {
  const { template } = translateTileTemplate(entered.trim())
  if (template === '' || !URL.canParse(template, base)) return null
  const url = new URL(template, base)
  return /^https?:$/.test(url.protocol) && !url.username && !url.password ? url : null
}

/** A parameter of an entered request as `name=value`. */
export function requestParameter(entered: string, name: string): string | undefined {
  const url = webAddress(entered)
  return url ? queryParts(url).find(part => partName(part) === name) : undefined
}

/**
 * Address of a service. Browsers load maps only over https, so an http address
 * becomes the same one with https. Null for text that is not a web address.
 */
export function serviceAddress(entered: string, base?: string): URL | null {
  const url = webAddress(entered, base)
  if (url === null) return null
  url.protocol = 'https:'
  url.hash = ''
  url.search = queryParts(url)
    .filter(part => !REQUEST_PARAMETERS.has(partName(part)))
    .join('&')
  return url
}

/** The address as part of a tile address. */
export function addressText(address: URL): string {
  const text = `${address.origin}${address.pathname}?${queryParts(address).join('&')}`
  // A curly bracket would otherwise be read as the start of a placeholder.
  return text.replaceAll('{', '%7B').replaceAll('}', '%7D').replace(/\?$/, '')
}

/**
 * Where a service wants its images to be requested. Parameters that only the
 * entered address has, for example a key, are added for the same server.
 */
export function imageAddress(named: string | null, entered: URL): URL {
  const url = named ? serviceAddress(named, entered.href) : null
  if (url === null) return entered
  if (url.host === entered.host) {
    const names = new Set(queryParts(url).map(partName))
    url.search = [...queryParts(url), ...queryParts(entered).filter(part => !names.has(partName(part)))].join('&')
  }
  return url
}
