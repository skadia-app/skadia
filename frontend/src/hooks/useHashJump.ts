import { type RefObject, useLayoutEffect, useRef } from 'react'
import { useLocation } from 'react-router-dom'

/** Calls back when the bar or any element around the target changes its size, as whatever grows above it makes one do. */
function watchLayout(target: HTMLElement, bar: HTMLElement | null | undefined, changed: () => void) {
  if (typeof ResizeObserver === 'undefined') return undefined
  const observer = new ResizeObserver(changed)
  if (bar) observer.observe(bar)
  for (let outer = target.parentElement; outer; outer = outer.parentElement) observer.observe(outer)
  return observer
}

/**
 * Jumps to the element the address names with its hash. `targetId` is that ID once the element is there, and
 * undefined while the hash means nothing here. `bar` is an element stuck to the top whose height moves the target.
 */
export function useHashJump(targetId: string | undefined, bar?: RefObject<HTMLElement | null>) {
  const { hash, key } = useLocation()
  const canceled = useRef(false)
  const landed = useRef(false)

  // The location key changes even when following the same link again.
  // Wait for conditional headings, then follow layout shifts from staged
  // rendering and estimated card heights only until the user moves on.
  useLayoutEffect(() => {
    canceled.current = false
    landed.current = false
  }, [hash, key])

  useLayoutEffect(() => {
    // A section that disappears and returns with fresh data is not a new jump.
    if (!hash || canceled.current || landed.current) return
    const controller = new AbortController()
    const options = { signal: controller.signal, passive: true }
    const target = targetId ? document.getElementById(targetId) : null
    const align = () => target?.scrollIntoView?.({ block: 'start', behavior: 'instant' })
    let observer: ResizeObserver | undefined
    const cleanup = () => {
      controller.abort()
      observer?.disconnect()
    }
    const stop = () => {
      canceled.current = true
      cleanup()
    }
    for (const event of ['pointerdown', 'wheel', 'keydown', 'touchstart']) window.addEventListener(event, stop, options)
    if (target) {
      landed.current = true
      target.focus({ preventScroll: true })
      target.addEventListener('blur', stop, options)
      align()
      observer = watchLayout(target, bar?.current, align)
    }
    return cleanup
  }, [hash, key, targetId, bar])
}
