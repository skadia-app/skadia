import { useLayoutEffect, useRef } from 'react'
import { Link, useLocation } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { fmtNumber } from '@/lib/format'

export interface QueueSection {
  id: string
  label: string
  count?: number
}

export default function QueueJumpLinks({ sections }: { sections: QueueSection[] }) {
  const { t } = useTranslation()
  const bar = useRef<HTMLElement>(null)
  const { hash, key, search } = useLocation()
  const canceled = useRef(false)
  const landed = useRef(false)
  const targetId = sections.find(section => '#' + section.id === hash)?.id
  const visible = sections.length > 1

  // Leave room for both sticky rows on keyboard navigation, including when
  // longer labels or counts wrap the links onto a second line.
  useLayoutEffect(() => {
    const nav = bar.current
    if (!nav || typeof ResizeObserver === 'undefined') return
    const style = document.documentElement.style
    const previous = style.scrollPaddingTop
    const measure = () => {
      style.scrollPaddingTop = `calc(${getComputedStyle(nav).top} + ${nav.offsetHeight}px + 0.75rem)`
    }
    measure()
    const observer = new ResizeObserver(measure)
    observer.observe(nav)
    return () => {
      observer.disconnect()
      style.scrollPaddingTop = previous
    }
  }, [visible])

  // The location key changes even when following the same link again.
  // Wait for conditional headings, then follow layout shifts from staged
  // rendering and estimated card heights only until the user moves on.
  useLayoutEffect(() => {
    canceled.current = false
    landed.current = false
    // Back to the unfragmented page restores scroll but can leave keyboard
    // focus several screens away, on the last heading or inside its section.
    const active = document.activeElement
    if (!hash && bar.current && !active?.closest('[role="dialog"], [role="alertdialog"], dialog')) {
      const previous = active?.closest('section[aria-labelledby]')?.getAttribute('aria-labelledby')
      const link = Array.from(bar.current.querySelectorAll('a')).find(item => item.hash === '#' + previous)
      link?.focus({ preventScroll: true })
    }
  }, [hash, key])

  useLayoutEffect(() => {
    // A section that disappears and returns with fresh data is not a new jump.
    if (!hash || canceled.current || landed.current) return
    const controller = new AbortController()
    const options = { signal: controller.signal, passive: true }
    const target = targetId ? document.getElementById(targetId) : null
    const align = () => target?.scrollIntoView?.({ block: 'start', behavior: 'instant' })
    const observer = typeof ResizeObserver !== 'undefined' ? new ResizeObserver(align) : null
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
      const nav = bar.current
      if (nav?.parentElement) {
        observer?.observe(nav)
        observer?.observe(nav.parentElement)
      }
    }
    return cleanup
  }, [hash, key, targetId])

  if (!visible) return null
  return (
    <nav
      ref={bar}
      aria-label={t('workshopOperations.fusionQueue.title')}
      className="sticky top-[calc(3.5rem+1px)] z-10 -mx-4 flex flex-wrap gap-x-2 border-b border-neutral-200 bg-white px-2 text-xs font-medium sm:mx-0 sm:gap-x-6 sm:px-0 sm:text-sm dark:border-neutral-800 dark:bg-neutral-950"
    >
      {sections.map(({ id, label, count }) => (
        <Link
          key={id}
          to={{ search, hash: '#' + id }}
          className="rounded-sm py-2 tabular-nums underline decoration-accent-DEFAULT underline-offset-4 hover:decoration-2 focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
        >
          {label}
          {count != null && <> {fmtNumber(count)}</>}
        </Link>
      ))}
    </nav>
  )
}
