// The map library puts the sources of a map into its lower right corner.

const GAP = 6 // px

/**
 * Reserves the full height of the attribution so the bottom row can use
 * the width above it, including when the sources expand or wrap.
 */
export function keepControlsAboveAttribution(map: HTMLElement): () => void {
  const attribution = map.querySelector<HTMLElement>('.maplibregl-ctrl-attrib')
  const holder = map.parentElement
  if (!attribution || !holder) return () => {}

  // Leave room to work with the map and its controls when the sources are long.
  const limitHeight = () => {
    attribution.style.maxHeight = `${Math.floor(map.clientHeight * 0.4)}px`
  }
  attribution.style.overflowY = 'auto'

  const update = () => {
    limitHeight()
    const { top, height } = attribution.getBoundingClientRect()
    if (height === 0) holder.style.removeProperty('--map-controls-bottom')
    else
      holder.style.setProperty(
        '--map-controls-bottom',
        `${Math.ceil(map.getBoundingClientRect().bottom - top) + GAP}px`,
      )
  }
  const observer = new ResizeObserver(update)
  observer.observe(attribution)
  observer.observe(map)
  return () => {
    observer.disconnect()
    holder.style.removeProperty('--map-controls-bottom')
    attribution.style.removeProperty('max-height')
    attribution.style.removeProperty('overflow-y')
  }
}
