import { DEFAULT_TAG_COLOR, safeCssColor } from '@/lib/cssColor'
import { getTagTextColor } from '@/lib/tagUtils'

export interface LocationTagPinData {
  id: string
  name: string
  color: string | null | undefined
  activity_count: number
  hasZone: boolean
}

/**
 * Builds the map pin of a location tag: `el`, the MapLibre root element
 * (which carries only the MapLibre transform), and `inner`, its scalable
 * first child holding the colored circle and the tail. The tag color is set
 * as single style properties after `safeCssColor`.
 */
export function createLocationTagPinElement(tag: LocationTagPinData): { el: HTMLDivElement; inner: HTMLDivElement } {
  const color = safeCssColor(tag.color, DEFAULT_TAG_COLOR)

  const el = document.createElement('div')
  el.style.cssText = 'width: 36px; cursor: pointer;'
  el.dataset.tagId = tag.id

  const inner = document.createElement('div')
  inner.style.cssText = `
    display: inline-flex;
    flex-direction: column;
    align-items: center;
    width: 36px;
    transform-origin: bottom center;
  `

  const circle = document.createElement('div')
  circle.style.cssText = `
    width: 32px;
    height: 32px;
    border-radius: 50%;
    display: flex;
    align-items: center;
    justify-content: center;
    font-size: 11px;
    font-weight: 700;
    flex-shrink: 0;
  `
  circle.style.backgroundColor = color
  circle.style.color = getTagTextColor(color)
  if (tag.hasZone) {
    circle.style.border = '3px solid rgba(255,255,255,0.95)'
    circle.style.boxShadow = `0 0 0 2px ${color}, 0 2px 8px rgba(0,0,0,0.4)`
  } else {
    circle.style.border = '2px solid rgba(255,255,255,0.9)'
    circle.style.boxShadow = '0 2px 6px rgba(0,0,0,0.4)'
  }
  circle.textContent = tag.activity_count > 0 ? String(tag.activity_count) : tag.name.charAt(0).toUpperCase()

  const tail = document.createElement('div')
  tail.style.cssText = `
    width: 0;
    height: 0;
    border-left: 6px solid transparent;
    border-right: 6px solid transparent;
    border-top-width: 8px;
    border-top-style: solid;
    flex-shrink: 0;
  `
  tail.style.borderTopColor = color

  inner.appendChild(circle)
  inner.appendChild(tail)
  el.appendChild(inner)
  return { el, inner }
}
