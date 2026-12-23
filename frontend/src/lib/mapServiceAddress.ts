// The address of a map service, apart from the parameters of a single request.
import { translateTileTemplate } from '@/lib/tileTemplate'
import { addParameters, queryValue } from '@/lib/wmsAddress'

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
  'acceptversions',
  'layer',
  'style',
  'tilematrixset',
  'tilematrix',
  'tilerow',
  'tilecol',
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

function secureAddress(entered: string, base?: string): URL | null {
  const url = webAddress(entered, base)
  if (url === null) return null
  url.protocol = 'https:'
  url.hash = ''
  return url
}

const partValue = (part: string | undefined): string | undefined => part && [...new URLSearchParams(part).values()][0]

const requestPart = (url: URL, name: string) => queryParts(url).find(part => partName(part) === name)

/** Value of a parameter of an entered request. */
const requestParameter = (url: URL, name: string): string | undefined => partValue(requestPart(url, name))

/** The names in a list of an address for images, among those the service offers. */
function requestedNames(address: string, list: 'layers' | 'styles', offered: readonly string[]): string[] {
  const url = webAddress(address)
  const names = (url && requestPart(url, list))?.replace(/^[^=]*=?/, '')
  if (!names) return []
  return (
    names
      .split(',')
      .map(part => partValue(`name=${part}`) ?? '')
      // An escaped comma belongs to a name, but some programs also escape those between the names.
      .flatMap(name => (offered.includes(name) ? [name] : name.split(',')))
  )
}

/** The names of the layers that an address for images asks for, among those the service offers. */
export const requestedLayers = (address: string, offered: readonly string[]): string[] =>
  requestedNames(address, 'layers', offered).filter(Boolean)

/** The style of each of these layers, among those the service offers; an empty one leaves it to the service. */
export const requestedStyles = (address: string, offered: readonly string[]): string[] =>
  requestedNames(address, 'styles', offered)

/** Whether an address asks a map service (WMS) for images, so that the service can be asked about its layers. */
export function asksForImages(address: string): boolean {
  const url = webAddress(address)
  return url !== null && requestParameter(url, 'request')?.toLowerCase() === 'getmap'
}

/**
 * Address of a service. Browsers load maps only over https, so an http address
 * becomes the same one with https. Null for text that is not a web address.
 */
export function serviceAddress(entered: string, base?: string): URL | null {
  const url = secureAddress(entered, base)
  if (url === null) return null
  url.search = queryParts(url)
    .filter(part => !REQUEST_PARAMETERS.has(partName(part)))
    .join('&')
  return url
}

/** True for the address of a file with the capabilities instead of a service that answers requests. */
export const isDocument = (address: URL): boolean => /\.xml$/i.test(address.pathname)

/** The address as part of a tile address. */
export function addressText(address: URL): string {
  const text = `${address.origin}${address.pathname}?${queryParts(address).join('&')}`
  // A curly bracket would otherwise be read as the start of a placeholder.
  return text.replaceAll('{', '%7B').replaceAll('}', '%7D').replace(/\?$/, '')
}

/** Adds parameters that only the entered address has, for example a key, if both are on the same server. */
function withEntered(url: URL, entered: URL): URL {
  if (url.host !== entered.host) return url
  const names = new Set(queryParts(url).map(partName))
  url.search = [...queryParts(url), ...queryParts(entered).filter(part => !names.has(partName(part)))].join('&')
  return url
}

/** Where a service wants its images to be requested. */
export function imageAddress(named: string | null, entered: URL): URL {
  const url = named ? serviceAddress(named, entered.href) : null
  return url ? withEntered(url, entered) : entered
}

/** Address of the image with a legend that the service at the entered address names. */
export function legendAddress(named: string, entered: string): string | undefined {
  const service = serviceAddress(entered)
  const url = service && secureAddress(named, service.href)
  return url ? withEntered(url, service).href : undefined
}

/** An address for single tiles that a service names, with the placeholders of the tile address. */
export function tileAddress(named: string, entered: URL): string | null {
  const url = secureAddress(named, entered.href)
  return url && addressText(withEntered(url, entered)).replace(/%7B([xyz])%7D/g, '{$1}')
}

/**
 * Where the capabilities of an entered service can be. The kind of service is
 * asked for first that the address suggests, and only that one if it names it.
 */
export function capabilitiesAddresses(entered: string): string[] {
  const url = secureAddress(entered)
  const service = serviceAddress(entered)
  if (url === null || service === null) return []
  if (isDocument(url)) return [url.href]
  const kind = requestParameter(url, 'service')?.toUpperCase()
  // A version was chosen on purpose; without one the service names its latest.
  const version = kind === 'WMTS' ? undefined : requestParameter(url, 'version')
  const wms = addParameters(addressText(service), [
    'SERVICE=WMS',
    ...(version ? [`VERSION=${queryValue(version)}`] : []),
    'REQUEST=GetCapabilities',
  ])
  const wmts = addParameters(addressText(service), ['SERVICE=WMTS', 'REQUEST=GetCapabilities'])
  if (kind === 'WMS') return [wms]
  if (kind === 'WMTS') return [wmts]
  return /wmts/i.test(url.href) ? [wmts, wms] : [wms, wmts]
}
