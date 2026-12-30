import { useRef, useEffect, useState } from 'react'

const SEARCH_MIN_WIDTH_PX = 160
const BUTTONS_MIN_WIDTH_PX = 110
const SEARCH_TOP_PX = 12
const GAP_PX = 8

// Below all rows of the buttons.
const belowButtons = (map: DOMRect, buttons: DOMRect) => buttons.bottom - map.top + 6

// Keep search centred when there is room. Move it only as far as the
// visible tools require. On a very narrow map it goes below the trigger.
function searchPlacement(map?: DOMRect, buttons?: DOMRect, area?: DOMRect, search?: DOMRect) {
  if (!map || !buttons?.width || !area || !search?.width) return null
  const centre = area.left + area.width / 2
  const rightEdge = buttons.left - GAP_PX
  if (area.left + search.width > rightEdge) {
    return { top: belowButtons(map, buttons), shift: 0 }
  }
  return { top: SEARCH_TOP_PX, shift: Math.max(0, centre + search.width / 2 - rightEdge) }
}

interface BottomLayout {
  readoutLeftPx: number
  showMapScale: boolean
  showMouseCoordinates: boolean
  difficultyLegendOffsetPx: number
}

const EMPTY_BOTTOM_LAYOUT: BottomLayout = {
  readoutLeftPx: 0,
  showMapScale: false,
  showMouseCoordinates: false,
  difficultyLegendOffsetPx: 0,
}

const EDGE_PX = 16

function horizontalRoom(map: DOMRect, occupied: DOMRect[]) {
  let left = map.left + EDGE_PX
  let widest = { left, width: 0 }
  for (const rect of occupied.sort((a, b) => a.left - b.left)) {
    const width = rect.left - GAP_PX - left
    if (width > widest.width) widest = { left, width }
    left = Math.max(left, rect.right + GAP_PX)
  }
  const width = map.right - EDGE_PX - left
  return width >= widest.width ? { left, width } : widest
}

function overlaps(a: DOMRect, b: DOMRect) {
  return a.left < b.right + GAP_PX && a.right + GAP_PX > b.left
}

type RowBounds = {
  map: DOMRect
  layers?: DOMRect
  view?: DOMRect
  raised: boolean
  legend?: DOMRect
  buttons?: DOMRect
  scale?: DOMRect
  coordinates?: DOMRect
}

function legendOffset({ legend, layers, view }: RowBounds, viewRaise: number) {
  if (!legend?.width) return 0
  const aboveLayers = layers && overlaps(legend, layers) ? layers.height + GAP_PX : 0
  const aboveViews = view && overlaps(legend, view) ? viewRaise + view.height + GAP_PX : 0
  return Math.max(aboveLayers, aboveViews)
}

function reserveRows(mapElement: HTMLElement, map: DOMRect, layerHeight: number, rowHeight: number) {
  for (const [property, value] of [
    ['--map-layer-row-height', layerHeight],
    ['--map-picker-height', rowHeight],
    ['--map-height', map.height],
    ['--map-inner-width', Math.max(0, map.width - 2 * EDGE_PX)],
  ] as const) {
    const pixels = `${value}px`
    if (mapElement.style.getPropertyValue(property) !== pixels) mapElement.style.setProperty(property, pixels)
  }
}

function readoutLayout(mapElement: HTMLElement, bounds: RowBounds, mouseCoordinatesEnabled: boolean): BottomLayout {
  const { map, layers, view, raised, legend, buttons, scale, coordinates } = bounds
  const occupied = [layers, raised ? undefined : view, legend].filter((rect): rect is DOMRect => !!rect?.width)
  const { left, width } = horizontalRoom(map, occupied)
  const layerHeight = layers?.height ?? 0
  const viewRaise = raised ? Math.max(36, layerHeight + GAP_PX) : 0
  const reservedBottom = Number.parseFloat(mapElement.style.getPropertyValue('--map-controls-bottom')) || EDGE_PX
  const rowHeight = Math.max(layerHeight, viewRaise + (view?.height ?? 0))
  reserveRows(mapElement, map, layerHeight, rowHeight)
  const readoutHeight = Math.max(scale?.height ?? 0, coordinates?.height ?? 0)
  const availableHeight = map.height - reservedBottom - rowHeight - Math.max(0, (buttons?.bottom ?? map.top) - map.top)
  const showMapScale = !!scale?.width && width >= scale.width && availableHeight >= readoutHeight
  const showMouseCoordinates =
    mouseCoordinatesEnabled && showMapScale && !!coordinates?.width && width >= scale.width + GAP_PX + coordinates.width

  return {
    readoutLeftPx: left - map.left,
    showMapScale,
    showMouseCoordinates,
    difficultyLegendOffsetPx: legendOffset(bounds, viewRaise),
  }
}

function sameLayout(a: BottomLayout, b: BottomLayout) {
  return (
    a.readoutLeftPx === b.readoutLeftPx &&
    a.showMapScale === b.showMapScale &&
    a.showMouseCoordinates === b.showMouseCoordinates &&
    a.difficultyLegendOffsetPx === b.difficultyLegendOffsetPx
  )
}

const boundsOf = (ref: React.RefObject<HTMLElement | null>) => ref.current?.getBoundingClientRect()

export function useMapLayout({ suspended = false, mouseCoordinatesEnabled = false, hasDifficultyLegend = false } = {}) {
  const mapRelativeRef = useRef<HTMLDivElement>(null)
  const toolRowRef = useRef<HTMLDivElement>(null)
  const topButtonsRef = useRef<HTMLDivElement>(null)
  const baseStylesFullRowRef = useRef<HTMLDivElement>(null)
  const collapsedRowRef = useRef<HTMLDivElement>(null)
  const viewModeGroupRef = useRef<HTMLDivElement>(null)
  const topAreaRef = useRef<HTMLDivElement>(null)
  const searchRef = useRef<HTMLDivElement>(null)
  const mapScaleRef = useRef<HTMLDivElement>(null)
  const mouseCoordinatesRef = useRef<HTMLDivElement>(null)
  const difficultyLegendRef = useRef<HTMLDivElement>(null)
  const [bottom, setBottom] = useState(EMPTY_BOTTOM_LAYOUT)
  const [searchTopPx, setSearchTopPx] = useState(SEARCH_TOP_PX)
  const [searchShiftPx, setSearchShiftPx] = useState(0)
  const [panelsTopPx, setPanelsTopPx] = useState(48)
  const [searchFits, setSearchFits] = useState(true)
  const [toolsCollapsed, setToolsCollapsed] = useState(false)
  const [topButtonsFit, setTopButtonsFit] = useState(true)
  const [baseStylesCollapsed, setBaseStylesCollapsedState] = useState(false)
  const [viewModesRaised, setViewModesRaised] = useState(false)
  function measureToolbar(map?: DOMRect, buttons?: DOMRect) {
    const search = boundsOf(searchRef)
    const placement = searchPlacement(map, buttons, boundsOf(topAreaRef), search)
    if (placement) {
      setSearchTopPx(placement.top)
      setSearchShiftPx(placement.shift)
    }
    if (map && buttons?.width) setPanelsTopPx(belowButtons(map, buttons))
    const roomPx = topAreaRef.current?.clientWidth ?? 0
    const toolsWidth = boundsOf(toolRowRef)?.width ?? 0
    const searchWidth = search?.width ?? 0
    if (toolsWidth) setToolsCollapsed(toolsWidth + GAP_PX + searchWidth > roomPx)
    setSearchFits(roomPx >= SEARCH_MIN_WIDTH_PX)
    setTopButtonsFit(roomPx >= BUTTONS_MIN_WIDTH_PX)
  }

  useEffect(() => {
    if (suspended) return
    let rafId = 0
    const measure = () => {
      const mapElement = mapRelativeRef.current
      const map = mapElement?.getBoundingClientRect()
      const buttons = boundsOf(topButtonsRef)
      measureToolbar(map, buttons)
      const base = boundsOf(baseStylesFullRowRef)
      const view = boundsOf(viewModeGroupRef)
      const collapsed = boundsOf(collapsedRowRef)
      if (base?.width && view?.width) {
        setBaseStylesCollapsedState(base.right + GAP_PX > view.left)
      }
      // Even the short row has no place beside the view modes on a phone.
      const raised = !!collapsed && !!view && collapsed.right + GAP_PX > view.left
      setViewModesRaised(raised)
      if (!map || !mapElement) return

      const next = readoutLayout(
        mapElement,
        {
          map,
          buttons,
          layers: baseStylesCollapsed ? collapsed : base,
          view,
          raised,
          legend: boundsOf(difficultyLegendRef),
          scale: boundsOf(mapScaleRef),
          coordinates: boundsOf(mouseCoordinatesRef),
        },
        mouseCoordinatesEnabled,
      )
      setBottom(previous => (sameLayout(previous, next) ? previous : next))
    }
    const schedule = () => {
      cancelAnimationFrame(rafId)
      rafId = requestAnimationFrame(measure)
    }
    schedule()
    const ro = new ResizeObserver(schedule)
    for (const ref of [
      mapRelativeRef,
      topAreaRef,
      topButtonsRef,
      toolRowRef,
      searchRef,
      baseStylesFullRowRef,
      collapsedRowRef,
      viewModeGroupRef,
      mapScaleRef,
      mouseCoordinatesRef,
      difficultyLegendRef,
    ]) {
      if (ref.current) ro.observe(ref.current)
    }
    // Attribution's measured reservation is set as an inline custom property.
    const bottomOffsetObserver = new MutationObserver(schedule)
    if (mapRelativeRef.current) bottomOffsetObserver.observe(mapRelativeRef.current, { attributeFilter: ['style'] })
    window.addEventListener('resize', schedule)
    return () => {
      cancelAnimationFrame(rafId)
      ro.disconnect()
      bottomOffsetObserver.disconnect()
      window.removeEventListener('resize', schedule)
    }
  }, [baseStylesCollapsed, hasDifficultyLegend, mouseCoordinatesEnabled, suspended])
  return {
    mapRelativeRef,
    topButtonsRef,
    toolRowRef,
    toolsCollapsed,
    baseStylesFullRowRef,
    collapsedRowRef,
    viewModeGroupRef,
    topAreaRef,
    searchRef,
    searchTopPx,
    searchShiftPx,
    panelsTopPx,
    searchFits,
    topButtonsFit,
    baseStylesCollapsed,
    viewModesRaised,
    mapScaleRef,
    mouseCoordinatesRef,
    difficultyLegendRef,
    ...bottom,
  }
}
