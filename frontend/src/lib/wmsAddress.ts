// Builds the addresses of requests to map services.

/** Names as part of a query. Colon and slash are common in them and stay readable. */
export const queryValue = (value: string): string =>
  encodeURIComponent(value).replaceAll('%3A', ':').replaceAll('%2F', '/')

/** The address with further parameters, which stay as they are written. */
export const addParameters = (address: string, parameters: string[]): string =>
  `${address}${address.includes('?') ? '&' : '?'}${parameters.join('&')}`

interface WmsTiles {
  version?: '1.1.1' | '1.3.0'
  /** The service draws the first one at the bottom. */
  layers: string[]
  /** One for each layer, empty for the one the service uses on its own. */
  styles?: string[]
  /** Code of the projection of the map as the service names it. */
  projection?: string
  format?: string
  transparent: boolean
  /** The user can choose the time. */
  withTime?: boolean
}

export function wmsTileTemplate(
  service: string,
  {
    version = '1.3.0',
    layers,
    styles = [],
    projection = 'EPSG:3857',
    format = 'image/png',
    transparent,
    withTime = false,
  }: WmsTiles,
): string {
  return addParameters(service, [
    'SERVICE=WMS',
    `VERSION=${version}`,
    'REQUEST=GetMap',
    `LAYERS=${layers.map(queryValue).join(',')}`,
    `STYLES=${styles.map(queryValue).join(',')}`,
    `${version === '1.3.0' ? 'CRS' : 'SRS'}=${queryValue(projection)}`,
    'BBOX={bbox-epsg-3857}',
    'WIDTH={width}',
    'HEIGHT={height}',
    `FORMAT=${queryValue(format)}`,
    `TRANSPARENT=${transparent ? 'TRUE' : 'FALSE'}`,
    ...(withTime ? ['TIME={time}'] : []),
  ])
}
