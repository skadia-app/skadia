// Made-up tile services for tests.

const HALF_WORLD = 20037508.3427892
/** Scale of zoom level 0 with tiles of 256 pixels. */
const WORLD_SCALE = 559082264.0287178

interface GridParts {
  name?: string
  crs?: string
  /** Names of the levels, from zoom level `from` on. */
  levels?: string[]
  from?: number
  tileSize?: number
  corner?: string
  /** Factor between the scale and that of the zoom level. */
  scale?: number
}

export function tileGrid({
  name = 'web',
  crs = 'urn:ogc:def:crs:EPSG::3857',
  levels = ['0', '1', '2', '3'],
  from = 0,
  tileSize = 256,
  corner = `-${HALF_WORLD} ${HALF_WORLD}`,
  scale = 1,
}: GridParts = {}): string {
  const matrices = levels.map(
    (level, i) => `<TileMatrix><ows:Identifier>${level}</ows:Identifier>
      <ScaleDenominator>${((WORLD_SCALE * 256) / tileSize / 2 ** (from + i)) * scale}</ScaleDenominator>
      <TopLeftCorner>${corner}</TopLeftCorner><TileWidth>${tileSize}</TileWidth><TileHeight>${tileSize}</TileHeight>
      <MatrixWidth>1</MatrixWidth><MatrixHeight>1</MatrixHeight></TileMatrix>`,
  )
  return `<TileMatrixSet><ows:Identifier>${name}</ows:Identifier><ows:SupportedCRS>${crs}</ows:SupportedCRS>${matrices.join('')}</TileMatrixSet>`
}

interface TileLayerParts {
  name?: string
  /** Levels that have tiles, per grid; null for all. */
  grids?: Record<string, string[] | null>
  styles?: string
  formats?: string[]
  content?: string
}

export function tileLayer({
  name = 'topo',
  grids = { web: null },
  styles = '<Style isDefault="true"><ows:Identifier>default</ows:Identifier></Style>',
  formats = ['image/png'],
  content = '',
}: TileLayerParts = {}): string {
  const links = Object.entries(grids).map(
    ([grid, levels]) =>
      `<TileMatrixSetLink><TileMatrixSet>${grid}</TileMatrixSet>${
        levels
          ? `<TileMatrixSetLimits>${levels.map(level => `<TileMatrixLimits><TileMatrix>${level}</TileMatrix></TileMatrixLimits>`).join('')}</TileMatrixSetLimits>`
          : ''
      }</TileMatrixSetLink>`,
  )
  return `<Layer><ows:Title>Karte ${name}</ows:Title><ows:Identifier>${name}</ows:Identifier>${styles}
    ${formats.map(format => `<Format>${format}</Format>`).join('')}${links.join('')}${content}</Layer>`
}

export const tileTemplate = (template: string, format = 'image/png'): string =>
  `<ResourceURL format="${format}" resourceType="tile" template="${template}"/>`

/** Where a service answers requests with parameters. */
export const tileRequests = (address: string, encoding = 'KVP'): string =>
  `<ows:OperationsMetadata><ows:Operation name="GetTile"><ows:DCP><ows:HTTP><ows:Get xlink:href="${address}">
    <ows:Constraint name="GetEncoding"><ows:AllowedValues><ows:Value>${encoding}</ows:Value></ows:AllowedValues></ows:Constraint>
  </ows:Get></ows:HTTP></ows:DCP></ows:Operation></ows:OperationsMetadata>`

export function wmts(contents: string, operations = ''): string {
  return `<?xml version="1.0" encoding="UTF-8"?>
<Capabilities xmlns="http://www.opengis.net/wmts/1.0" xmlns:ows="http://www.opengis.net/ows/1.1" xmlns:xlink="http://www.w3.org/1999/xlink" version="1.0.0">
  <ows:ServiceIdentification><ows:Title>Kacheln von Beispielland</ows:Title><ows:Fees>frei</ows:Fees><ows:AccessConstraints>NONE</ows:AccessConstraints></ows:ServiceIdentification>
  <ows:ServiceProvider><ows:ProviderName>Amt &amp; Söhne</ows:ProviderName></ows:ServiceProvider>
  ${operations}<Contents>${contents}</Contents>
</Capabilities>`
}
