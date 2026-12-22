// The only place that knows the placeholders of a raster tile address.
// Support for a further placeholder is added here and nowhere else.

/** Tile column, row and zoom, counted from the north-west corner. */
export interface TileCoordinate {
  z: number
  x: number
  y: number
}

/** Expand `{switch:a,b,c}` to a `tiles` array, returning N URLs. */
export function expandSwitch(template: string): string[] {
  const m = template.match(/\{switch:([a-z0-9]+(?:,[a-z0-9]+)*)\}/)
  if (!m) return [template]
  const tokens = m[1].split(',')
  return tokens.map(t => template.replace(m[0], t))
}

/** Value of each supported placeholder for one tile, by lower-case name. */
const PLACEHOLDER_VALUES = new Map<string, (tile: TileCoordinate) => string>([
  ['z', tile => String(tile.z)],
  ['x', tile => String(tile.x)],
  ['y', tile => String(tile.y)],
  // Standard resolution and the first server of older address forms.
  ['r', () => ''],
  ['ratio', () => ''],
  ['s', () => 'a'],
])

/**
 * Fills a template with one tile. Neighbouring tiles are spread over the
 * servers of a `{switch:…}`. Returns null when the template contains a
 * placeholder that is not supported.
 */
export function fillTileTemplate(template: string, tile: TileCoordinate): string | null {
  const servers = expandSwitch(template)
  let supported = true
  const url = servers[Math.abs(tile.x + tile.y) % servers.length].replace(/\{([^}]+)\}/g, (match, name: string) => {
    const value = PLACEHOLDER_VALUES.get(name.toLowerCase())
    if (value) return value(tile)
    supported = false
    return match
  })
  return supported ? url : null
}
