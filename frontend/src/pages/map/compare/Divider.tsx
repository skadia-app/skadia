import { ChevronsLeftRight } from 'lucide-react'
import { useRef } from 'react'
import { useTranslation } from 'react-i18next'

export function Divider({ value, change }: { value: number; change: (value: number) => void }) {
  const { t } = useTranslation()
  const drag = useRef<{ id: number; start: number; value: number } | null>(null)
  const set = (v: number) => change(Math.max(0, Math.min(100, v)))
  return (
    <>
      <div
        className="pointer-events-none absolute inset-y-0 w-0.5 -translate-x-1/2 bg-white shadow-[0_0_4px_#0009]"
        style={{ left: value + '%' }}
      />
      <button
        type="button"
        role="slider"
        aria-label={t('map.compare.divider')}
        aria-valuemin={0}
        aria-valuemax={100}
        aria-valuenow={Math.round(value)}
        aria-valuetext={t('map.compare.share', { percent: Math.round(value) })}
        className="absolute top-1/2 z-10 flex size-12 -translate-x-1/2 -translate-y-1/2 touch-none cursor-ew-resize items-center justify-center rounded-full border border-neutral-300 bg-white text-neutral-800 shadow-lg focus-visible:ring-2 focus-visible:ring-accent-DEFAULT dark:border-neutral-500 dark:bg-neutral-800 dark:text-white"
        style={{ left: 'clamp(24px, ' + value + '%, 100% - 24px)' }}
        onPointerDown={e => {
          if (!e.isPrimary || e.button !== 0) return
          e.currentTarget.setPointerCapture(e.pointerId)
          drag.current = { id: e.pointerId, start: e.clientX, value }
        }}
        onLostPointerCapture={() => {
          drag.current = null
        }}
        onPointerMove={e => {
          const d = drag.current
          const width = e.currentTarget.parentElement?.clientWidth
          if (d && d.id === e.pointerId && width) set(d.value + (100 * (e.clientX - d.start)) / width)
        }}
        onKeyDown={e => {
          const next: Record<string, number> = {
            ArrowLeft: value - 5,
            ArrowDown: value - 5,
            ArrowRight: value + 5,
            ArrowUp: value + 5,
            Home: 0,
            End: 100,
          }
          if (Object.hasOwn(next, e.key)) {
            e.preventDefault()
            set(next[e.key])
          }
        }}
      >
        <ChevronsLeftRight aria-hidden size={24} />
      </button>
    </>
  )
}
