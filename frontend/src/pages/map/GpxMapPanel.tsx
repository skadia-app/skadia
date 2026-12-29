import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { ChevronDown, ChevronUp, X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import type { PlannedRoute } from '@/api/routes'
import { GpxContents, gpxButton } from '@/components/GpxPreview'
import { otherDialogOpen, type GpxControls } from '@/hooks/useGpxPreview'
import type { GpxSelection } from '@/lib/gpx/selection'
import type { useGpxMap } from './useGpxMap'

interface Props extends ReturnType<typeof useGpxMap> {
  controls: GpxControls
  selection: GpxSelection
  planning: boolean
  locked?: boolean
  blocked: boolean
  onEditInPlanner?: (draft: PlannedRoute, selection: GpxSelection) => void
}

export function GpxMapPanel({ controls, selection, planning, blocked, locked, onEditInPlanner, ...chart }: Props) {
  const { t } = useTranslation()
  const title = useRef<HTMLHeadingElement>(null)
  const scroll = useRef<HTMLDivElement>(null)
  const [collapsed, setCollapsed] = useState(false)
  const { preview } = selection
  useLayoutEffect(() => {
    setCollapsed(false)
    title.current?.focus({ preventScroll: true })
    if (scroll.current) scroll.current.scrollTop = 0
  }, [preview])
  useLayoutEffect(() => {
    if (controls.problem || controls.reading) {
      setCollapsed(false)
      if (scroll.current) scroll.current.scrollTop = 0
    }
  }, [controls.problem, controls.reading])
  useEffect(() => {
    if (blocked) return
    function handleEscape(event: KeyboardEvent) {
      if (
        event.key !== 'Escape' ||
        event.defaultPrevented ||
        otherDialogOpen() ||
        document.querySelector('[role=menu], [role=listbox]')
      )
        return
      event.preventDefault()
      if (controls.problem || controls.reading) controls.cancel()
      else controls.close()
    }
    window.addEventListener('keydown', handleEscape)
    return () => window.removeEventListener('keydown', handleEscape)
  }, [blocked, controls])
  const Chevron = collapsed ? ChevronUp : ChevronDown
  return (
    <aside
      inert={locked}
      aria-label={t('gpx.title')}
      className={`order-last flex min-h-0 shrink-0 flex-col border-neutral-200 bg-white text-neutral-900 dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-100 border-t ${collapsed ? 'md:order-first md:w-12 md:[writing-mode:vertical-rl]' : 'h-[45%] md:order-first md:h-full md:w-[min(22rem,43vw)] md:border-r md:border-t-0'}`}
    >
      <div className="flex items-center gap-1 px-2 py-1">
        <h2 className="mr-auto px-1 text-sm font-semibold" tabIndex={-1} ref={title}>
          {t('gpx.title')}
        </h2>
        <button
          type="button"
          className="cursor-pointer rounded-lg p-2 hover:bg-neutral-100 dark:hover:bg-neutral-800"
          aria-expanded={!collapsed}
          aria-label={t(collapsed ? 'gpx.expand' : 'gpx.collapse')}
          onClick={() => {
            chart.onHoverFraction(null)
            setCollapsed(value => !value)
          }}
        >
          <Chevron size={17} aria-hidden />
        </button>
        <button
          type="button"
          className="flex cursor-pointer items-center gap-1 rounded-lg px-2 py-2 text-xs font-medium text-accent-DEFAULT hover:underline"
          onClick={controls.close}
        >
          {t(planning ? 'gpx.resume' : 'common.close')} <X size={15} aria-hidden />
        </button>
      </div>
      {!collapsed && (
        <div
          ref={scroll}
          className="min-h-0 flex-1 space-y-3 overflow-y-auto overscroll-contain border-t border-neutral-200 p-3 dark:border-neutral-700"
        >
          <GpxContents controls={controls} selection={selection} onEditInPlanner={onEditInPlanner} {...chart} />
          <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('gpx.passive')}</p>
          <button type="button" className={`${gpxButton} text-xs`} onClick={controls.remove}>
            {t('gpx.remove')}
          </button>
        </div>
      )}
    </aside>
  )
}
