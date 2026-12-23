// The map library puts the sources of a map into its lower right corner. Layers
// can name many of them, which then take several lines on a narrow map.

const PLAIN_LINE = 24 // px
const GAP = 6 // px

/**
 * Keeps the controls at the lower edge of a map above an attribution of several
 * lines: sets --map-controls-bottom on the element that holds map and controls.
 * Returns the function that ends this.
 */
export function keepControlsAboveAttribution(map: HTMLElement): () => void {
  const attribution = map.querySelector('.maplibregl-ctrl-attrib')
  const holder = map.parentElement
  if (!attribution || !holder) return () => {}
  const update = () => {
    const { classList } = attribution
    const folded = classList.contains('maplibregl-compact') && !classList.contains('maplibregl-compact-show')
    // Without sources to show, the map library hides the element. It then has no place to measure.
    const { top, height } = attribution.getBoundingClientRect()
    const needed = height === 0 ? 0 : map.getBoundingClientRect().bottom - top
    if (folded || needed <= PLAIN_LINE) holder.style.removeProperty('--map-controls-bottom')
    else holder.style.setProperty('--map-controls-bottom', `${Math.ceil(needed) + GAP}px`)
  }
  const observer = new ResizeObserver(update)
  observer.observe(attribution)
  return () => {
    observer.disconnect()
    holder.style.removeProperty('--map-controls-bottom')
  }
}
