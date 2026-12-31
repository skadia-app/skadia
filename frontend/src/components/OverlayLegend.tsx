import { useId, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { MapLayer, UserMapLayer } from '@/api/mapLayers'
import { useOverlayService } from '@/hooks/useOverlayService'
import { displayMapLayerName } from '@/lib/i18nDisplay'

/** The images with which the service of an overlay explains its colours, loaded on request. */
export default function OverlayLegend({ layer }: { layer: MapLayer | UserMapLayer }) {
  const { t } = useTranslation()
  const name = displayMapLayerName(layer, t)
  const [open, setOpen] = useState(false)
  /** Addresses of images that cannot be loaded. */
  const [failed, setFailed] = useState<readonly string[]>([])
  const contentId = useId()
  const contentRef = useRef<HTMLDivElement>(null)
  const revealed = useRef(false)
  // A legend hardly ever changes, but reading it takes some services long.
  const { data, isError, isLoading } = useOverlayService(layer, { enabled: open, staleTime: Infinity })
  const legends = data?.legends ?? []
  const named = legends.length > 1
  const shown = legends.filter(({ address }) => !failed.includes(address))

  function toggle() {
    setOpen(!open)
    setFailed([])
    revealed.current = false
  }
  /** On a phone it opens below the visible part of the layer list. Later images do not move the list again. */
  function reveal() {
    if (!revealed.current) contentRef.current?.scrollIntoView({ block: 'nearest' })
    revealed.current = true
  }
  return (
    <div className="text-[11px] text-neutral-600 dark:text-neutral-300">
      <button
        type="button"
        onClick={toggle}
        aria-expanded={open}
        aria-controls={contentId}
        aria-label={t('map.layers.legend.of', { name })}
        className="min-h-6 text-accent-DEFAULT hover:underline cursor-pointer"
      >
        {t('map.layers.legend.show')}
      </button>
      <div id={contentId} hidden={!open}>
        {open && shown.length > 0 && (
          <div
            ref={contentRef}
            role="group"
            aria-label={t('map.layers.legend.of', { name })}
            // For the keyboard, which scrolls what has the focus.
            tabIndex={0}
            className="max-h-[min(12rem,30dvh)] space-y-1 overflow-auto rounded focus-visible:outline-2 focus-visible:outline-accent-DEFAULT"
          >
            {shown.map(({ address, title }) => (
              <figure key={address}>
                {named && <figcaption className="mb-0.5">{title}</figcaption>}
                {/* The images are drawn for a white background. */}
                <img
                  src={address}
                  alt={t('map.layers.legend.of', { name: title })}
                  referrerPolicy="no-referrer"
                  onLoad={reveal}
                  onError={() => setFailed(before => [...before, address])}
                  className="max-w-none rounded bg-white p-1"
                />
              </figure>
            ))}
          </div>
        )}
      </div>
      <div role="status">
        {open && isLoading && t('map.layers.legend.loading')}
        {open && isError && !data && t('map.layers.legend.unreachable')}
        {legends
          .filter(({ address }) => failed.includes(address))
          .map(({ address, title }) => (
            <p key={address}>
              {named && `${title}: `}
              {t('map.layers.legend.unreachable')}
            </p>
          ))}
        {open && data && legends.length === 0 && t('map.layers.legend.none')}
      </div>
    </div>
  )
}
