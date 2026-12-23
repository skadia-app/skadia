import { useEffect, useRef, useState, type ReactNode } from 'react'

/**
 * A horizontally scrolling strip without a native scrollbar, e.g. for tabs.
 * Edges that hide more fade out, which tells that the strip scrolls. The
 * strip clips what reaches beyond it, so a tab draws its focus ring inside.
 */
export function ScrollFade({ className = '', children }: { className?: string; children: ReactNode }) {
  const strip = useRef<HTMLDivElement>(null)
  const [edges, setEdges] = useState({ start: false, end: false })

  useEffect(() => {
    const element = strip.current
    if (!element) return
    function measure() {
      if (!element) return
      const offset = Math.abs(element.scrollLeft)
      const hidden = element.scrollWidth - element.clientWidth
      const next = { start: offset > 1, end: hidden - offset > 1 }
      setEdges(current => (current.start === next.start && current.end === next.end ? current : next))
    }
    measure()
    element.addEventListener('scroll', measure, { passive: true })
    const observer = typeof ResizeObserver === 'undefined' ? undefined : new ResizeObserver(measure)
    observer?.observe(element)
    if (element.firstElementChild) observer?.observe(element.firstElementChild)
    return () => {
      element.removeEventListener('scroll', measure)
      observer?.disconnect()
    }
  }, [])

  const fade = '1.5rem'
  const mask =
    edges.start || edges.end
      ? `linear-gradient(to right, ${edges.start ? 'transparent' : 'black'}, black ${fade}, black calc(100% - ${fade}), ${edges.end ? 'transparent' : 'black'})`
      : undefined
  return (
    <div
      ref={strip}
      data-fade-start={edges.start || undefined}
      data-fade-end={edges.end || undefined}
      className={`overflow-x-auto [&_[role=tab]]:focus-visible:ring-accent-DEFAULT [&_[role=tab]]:focus-visible:ring-offset-0 [&_[role=tab]]:focus-visible:ring-inset [scrollbar-width:none] [&::-webkit-scrollbar]:hidden ${className}`}
      style={mask ? { maskImage: mask, WebkitMaskImage: mask } : undefined}
    >
      {children}
    </div>
  )
}
