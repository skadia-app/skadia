import { useRef, useEffect, useState } from 'react'

export function useMapLayout() {
  const mapRelativeRef = useRef<HTMLDivElement>(null)
  const topButtonsRef = useRef<HTMLDivElement>(null)
  const baseStylesFullRowRef = useRef<HTMLDivElement>(null)
  const collapsedRowRef = useRef<HTMLDivElement>(null)
  const viewModeGroupRef = useRef<HTMLDivElement>(null)
  const searchRef = useRef<HTMLDivElement>(null)
  const [topOverlap, setTopOverlap] = useState(false)
  const [baseStylesCollapsed, setBaseStylesCollapsedState] = useState(false)
  const [viewModesRaised, setViewModesRaised] = useState(false)
  useEffect(() => {
    let rafId = 0
    const measure = () => {
      const buttons = topButtonsRef.current?.getBoundingClientRect()
      const search = searchRef.current?.getBoundingClientRect()
      const base = baseStylesFullRowRef.current?.getBoundingClientRect()
      const view = viewModeGroupRef.current?.getBoundingClientRect()
      const collapsed = collapsedRowRef.current?.getBoundingClientRect()
      const gap = 8
      if (buttons && search && buttons.width > 0 && search.width > 0) {
        setTopOverlap(search.right + gap > buttons.left)
      }
      if (base && view && base.width > 0 && view.width > 0) {
        setBaseStylesCollapsedState(base.right + gap > view.left)
      }
      // Even the short row has no place beside the view modes on a phone.
      setViewModesRaised(!!collapsed && !!view && collapsed.right + gap > view.left)
    }
    const schedule = () => {
      cancelAnimationFrame(rafId)
      rafId = requestAnimationFrame(measure)
    }
    schedule()
    const ro = new ResizeObserver(schedule)
    if (mapRelativeRef.current) ro.observe(mapRelativeRef.current)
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
    searchRef,
    topOverlap,
    baseStylesCollapsed,
    viewModesRaised,
  }
}
