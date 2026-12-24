import { useRef, useEffect, useState } from 'react'

const SEARCH_MIN_WIDTH_PX = 160
const BUTTONS_MIN_WIDTH_PX = 110
const SEARCH_TOP_PX = 12
const GAP_PX = 8

// The search is beside the buttons, or below all their rows when it would cover them.
function searchTop(map?: DOMRect, buttons?: DOMRect, search?: DOMRect): number | null {
  if (!map || !buttons?.width || !search?.width) return null
  return search.right + GAP_PX > buttons.left ? buttons.bottom - map.top + 6 : SEARCH_TOP_PX
}

export function useMapLayout() {
  const mapRelativeRef = useRef<HTMLDivElement>(null)
  const topButtonsRef = useRef<HTMLDivElement>(null)
  const baseStylesFullRowRef = useRef<HTMLDivElement>(null)
  const collapsedRowRef = useRef<HTMLDivElement>(null)
  const viewModeGroupRef = useRef<HTMLDivElement>(null)
  const topAreaRef = useRef<HTMLDivElement>(null)
  const searchRef = useRef<HTMLDivElement>(null)
  const [searchTopPx, setSearchTopPx] = useState(SEARCH_TOP_PX)
  const [searchFits, setSearchFits] = useState(true)
  const [topButtonsFit, setTopButtonsFit] = useState(true)
  const [baseStylesCollapsed, setBaseStylesCollapsedState] = useState(false)
  const [viewModesRaised, setViewModesRaised] = useState(false)
  useEffect(() => {
    let rafId = 0
    const measure = () => {
      const searchTopNow = searchTop(
        mapRelativeRef.current?.getBoundingClientRect(),
        topButtonsRef.current?.getBoundingClientRect(),
        searchRef.current?.getBoundingClientRect(),
      )
      if (searchTopNow !== null) setSearchTopPx(searchTopNow)
      const roomPx = topAreaRef.current?.clientWidth ?? 0
      setSearchFits(roomPx >= SEARCH_MIN_WIDTH_PX)
      setTopButtonsFit(roomPx >= BUTTONS_MIN_WIDTH_PX)
      const base = baseStylesFullRowRef.current?.getBoundingClientRect()
      const view = viewModeGroupRef.current?.getBoundingClientRect()
      const collapsed = collapsedRowRef.current?.getBoundingClientRect()
      if (base && view && base.width > 0 && view.width > 0) {
        setBaseStylesCollapsedState(base.right + GAP_PX > view.left)
      }
      // Even the short row has no place beside the view modes on a phone.
      setViewModesRaised(!!collapsed && !!view && collapsed.right + GAP_PX > view.left)
    }
    const schedule = () => {
      cancelAnimationFrame(rafId)
      rafId = requestAnimationFrame(measure)
    }
    schedule()
    const ro = new ResizeObserver(schedule)
    if (mapRelativeRef.current) ro.observe(mapRelativeRef.current)
    if (topAreaRef.current) ro.observe(topAreaRef.current)
    if (topButtonsRef.current) ro.observe(topButtonsRef.current)
    if (baseStylesFullRowRef.current) ro.observe(baseStylesFullRowRef.current)
    if (collapsedRowRef.current) ro.observe(collapsedRowRef.current)
    if (viewModeGroupRef.current) ro.observe(viewModeGroupRef.current)
    window.addEventListener('resize', schedule)
    return () => {
      cancelAnimationFrame(rafId)
      ro.disconnect()
      window.removeEventListener('resize', schedule)
    }
  }, [baseStylesCollapsed])
  return {
    mapRelativeRef,
    topButtonsRef,
    baseStylesFullRowRef,
    collapsedRowRef,
    viewModeGroupRef,
    topAreaRef,
    searchRef,
    searchTopPx,
    searchFits,
    topButtonsFit,
    baseStylesCollapsed,
    viewModesRaised,
  }
}
