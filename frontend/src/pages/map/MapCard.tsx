import { useEffect, useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { X } from 'lucide-react'
import type { NoticeParty } from '@/api/geoNotices'
import { computeInitialPopoverPosition } from '@/components/map/trackInspectorGeometry'
import { Spinner } from '@/components/ui/Spinner'

const INSETS = { top: 12, right: 12, bottom: 12, left: 12 }
export const CARD_BUTTON =
  'p-1 rounded-md text-neutral-500 hover:text-neutral-800 hover:bg-neutral-200/60 dark:hover:text-neutral-200 dark:hover:bg-neutral-800 cursor-pointer transition-colors disabled:opacity-40 disabled:cursor-not-allowed pointer-coarse:p-2.5'

/** Details about the place of a click: next to it, or at the bottom of a narrow window. */
export function MapCard({
  label,
  title,
  actions,
  point,
  containerRef,
  onClose,
  children,
}: {
  /** The name of the card for screen readers. */
  label: string
  title: string
  /** Buttons before the one that closes the card. */
  actions?: ReactNode
  point: { x: number; y: number }
  containerRef: React.RefObject<HTMLElement | null>
  onClose: () => void
  children: ReactNode
}) {
  const { t } = useTranslation()
  const panelRef = useRef<HTMLDivElement>(null)
  const [position, setPosition] = useState(point)
  useLayoutEffect(() => {
    const [panel, container] = [panelRef.current, containerRef.current]
    if (!panel || !container) return
    const place = () => {
      const size = { width: container.clientWidth, height: container.clientHeight }
      const own = { width: panel.offsetWidth, height: panel.offsetHeight }
      setPosition(computeInitialPopoverPosition(point, size, own, INSETS))
    }
    place()
    const observer = new ResizeObserver(place)
    observer.observe(panel)
    observer.observe(container)
    return () => observer.disconnect()
  }, [point, containerRef])

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || e.defaultPrevented) return
      if (document.querySelector('[aria-modal="true"], [role="menu"], [role="listbox"]')) return
      e.preventDefault()
      onClose()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [onClose])

  return (
    <div
      ref={panelRef}
      role="dialog"
      aria-label={label}
      style={{ '--x': `${position.x}px`, '--y': `${position.y}px` } as React.CSSProperties}
      className="absolute z-30 flex max-h-[min(26rem,calc(100%-1.5rem))] flex-col overflow-hidden rounded-xl border border-neutral-200 bg-white text-xs text-neutral-700 shadow-xl max-sm:inset-x-2 max-sm:bottom-2 max-sm:max-h-[60%] sm:left-(--x) sm:top-(--y) sm:w-80 dark:border-neutral-800 dark:bg-neutral-900 dark:text-neutral-300"
    >
      <div className="flex items-center gap-1 border-b border-neutral-200 bg-neutral-50 py-1.5 pr-1.5 pl-3 dark:border-neutral-800 dark:bg-neutral-900/70">
        <span className="min-w-0 flex-1 truncate font-semibold">{title}</span>
        {actions}
        <button type="button" className={CARD_BUTTON} aria-label={t('common.close')} onClick={onClose}>
          <X className="h-4 w-4" />
        </button>
      </div>
      <div className="min-h-0 overflow-y-auto [overflow-wrap:anywhere]">{children}</div>
    </div>
  )
}

/** Instead of the details: the reason why there are none, with another attempt after a failure. */
export function CardPlaceholder({ message, onRetry }: { message?: string; onRetry?: () => void }) {
  const { t } = useTranslation()
  if (!message)
    return (
      <div className="flex justify-center py-4">
        <Spinner />
      </div>
    )
  if (!onRetry) return <p className="px-3 py-3">{message}</p>
  return (
    <div className="flex items-center justify-between gap-2 px-3 py-3">
      <p>{message}</p>
      <button type="button" className="text-accent-DEFAULT hover:underline cursor-pointer" onClick={onRetry}>
        {t('common.retry')}
      </button>
    </div>
  )
}

export function CardRow({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="flex gap-2">
      <dt className="w-24 shrink-0 text-neutral-500 dark:text-neutral-400">{label}</dt>
      <dd className="min-w-0 flex-1">{children}</dd>
    </div>
  )
}

export function PartyName({ party: { name, url } }: { party: NoticeParty }) {
  if (!url) return name
  return (
    <a href={url} target="_blank" rel="noopener noreferrer" className="text-accent-DEFAULT hover:underline">
      {name}
    </a>
  )
}
