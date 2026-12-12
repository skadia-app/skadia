// The browser loads map layers directly from their servers, and the page's
// content policy only lets it load images and data from https servers. Layers
// saved with a plain http address before https was required stay empty until
// their address is changed; the layer lists and, for the user's own
// overlays, the map's layer panel mark them.

/** True when a stored layer address uses plain http. */
export function isPlainHttpAddress(address: string | null | undefined): boolean {
  return (address ?? '').trim().toLowerCase().startsWith('http://')
}

/** True when the layer's tile or style address uses plain http. */
export function layerNeedsHttpsAddress(layer: { url_template?: string | null; style_url?: string | null }): boolean {
  return isPlainHttpAddress(layer.url_template) || isPlainHttpAddress(layer.style_url)
}
