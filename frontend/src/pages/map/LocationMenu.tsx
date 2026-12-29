import { useEffect, useLayoutEffect, useRef, useState, type RefObject } from 'react'
import { Copy, ExternalLink, MapPinPlus, Pencil, Monitor, Ruler } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { computeInitialPopoverPosition } from '@/components/map/trackInspectorGeometry'
import { useDialogFocus } from '@/hooks/useDialogFocus'
import { Marker, type Map as MapLibreMap } from '@/lib/maplibre'
import { formatMapCoordinates, type MapCoordinates } from '@/lib/mapCoordinates'
import type { PointDrag } from '@/lib/mapPointDrag'
import { useToast } from '@/lib/toast'
import { attachLocationGestures, type LocationSelection } from './locationGestures'

const mark =
  'pointer-events-none size-3.5 rounded-full bg-accent-DEFAULT border-2 border-white shadow-[0_0_0_1px_#0006,0_1px_5px_#0007]'
const action =
  'flex w-full items-center gap-2.5 rounded-md px-2.5 py-2.5 text-left hover:bg-neutral-100 dark:hover:bg-neutral-800 focus-visible:outline-2 focus-visible:outline-accent-DEFAULT focus-visible:-outline-offset-2 cursor-pointer'

export function useLocationMenu(
  map: MapLibreMap | null,
  markerDrag: RefObject<PointDrag | null>,
  enabled: boolean,
  styleKey: string | null,
  viewMode: string,
) {
  const menu = useRef<HTMLDivElement>(null)
  const [selection, select] = useState<LocationSelection | null>(null)
  const [searchPoint, setSearchPoint] = useState<MapCoordinates | null>(null)

  useEffect(() => {
    select(null)
    if (!map || !enabled) return
    return attachLocationGestures(map, {
      menu,
      markerDrag,
      select(next) {
        if (next) {
          setSearchPoint(null)
          map.getCanvas().focus({ preventScroll: true })
        }
        select(next)
      },
    })
  }, [map, markerDrag, enabled, styleKey, viewMode])

  useEffect(() => {
    if (!map || !searchPoint) return
    const element = document.createElement('div')
    element.className = mark
    element.setAttribute('aria-hidden', 'true')
    const marker = new Marker({ element }).setLngLat(searchPoint).addTo(map)
    return () => {
      marker.remove()
    }
  }, [map, searchPoint])

  return { menu, selection, setSearchPoint, close: () => select(null) }
}

interface Props {
  selection: LocationSelection
  menu: RefObject<HTMLDivElement | null>
  close: () => void
  openNewTag: (point: MapCoordinates) => void
  ruler?: { hasPoints: boolean; closed: boolean; measure: (point: MapCoordinates, replace: boolean) => void }
}

export function LocationMenu({ selection, menu, close, openNewTag, ruler }: Props) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const { panelRef, handleFocus, handleKeyDown } = useDialogFocus(close)
  const { point, zoom, x, y } = selection
  const coordinates = formatMapCoordinates(point)
  const [manual, setManual] = useState(false)
  const input = useRef<HTMLInputElement>(null)
  const links = [
    { editor: 'id', label: t('map.locationMenu.edit'), Icon: Pencil },
    { editor: 'remote', label: t('map.locationMenu.remote'), Icon: Monitor },
  ]

  useLayoutEffect(() => {
    const panel = panelRef.current
    const container = panel?.parentElement
    if (!panel || !container) return
    const position = () => {
      const pos = computeInitialPopoverPosition(
        { x, y },
        container.getBoundingClientRect(),
        panel.getBoundingClientRect(),
      )
      panel.style.left = pos.x + 'px'
      panel.style.top = pos.y + 'px'
    }
    position()
    const observer = new ResizeObserver(position)
    observer.observe(panel)
    return () => observer.disconnect()
  }, [panelRef, x, y])

  useLayoutEffect(() => {
    if (manual) {
      input.current?.focus()
      input.current?.select()
    }
  }, [manual])

  async function copy() {
    const panel = panelRef.current
    try {
      await navigator.clipboard.writeText(coordinates)
    } catch {
      if (panel?.isConnected) setManual(true)
      return
    }
    if (!panel?.isConnected) return
    addToast({ type: 'success', title: t('map.locationMenu.copied') })
    close()
  }

  return (
    <div ref={menu} className="absolute inset-0 z-30 pointer-events-none">
      <div
        aria-hidden="true"
        className={mark + ' absolute -translate-x-1/2 -translate-y-1/2'}
        style={{ left: x, top: y }}
      />
      <div
        ref={panelRef}
        role="dialog"
        aria-label={t('map.locationMenu.title')}
        tabIndex={-1}
        onFocus={handleFocus}
        onKeyDown={handleKeyDown}
        className="absolute pointer-events-auto w-72 max-w-[calc(100%-24px)] max-h-[calc(100%-24px)] overflow-auto overscroll-contain rounded-xl border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-neutral-900 dark:text-neutral-100 shadow-xl p-1 text-sm"
      >
        <div className="divide-y divide-neutral-200 dark:divide-neutral-700">
          {manual ? (
            <label className="block p-2 text-xs">
              {t('map.locationMenu.manual')}
              <input
                ref={input}
                value={coordinates}
                readOnly
                onClick={e => e.currentTarget.select()}
                className="mt-1 w-full select-all text-sm font-mono text-accent-DEFAULT"
              />
            </label>
          ) : (
            <button
              type="button"
              className={action + ' justify-between font-mono tabular-nums'}
              onClick={copy}
              title={t('map.locationMenu.copy')}
            >
              <span className="sr-only">{t('map.locationMenu.copy')}</span>
              <span>{coordinates}</span>
              <Copy aria-hidden="true" className="size-4 shrink-0 text-accent-DEFAULT" />
            </button>
          )}
          <div className="py-1">
            {ruler &&
              (ruler.hasPoints ? [false, true] : [true]).map(replace => (
                <button
                  type="button"
                  key={String(replace)}
                  className={action}
                  onClick={() => {
                    close()
                    ruler.measure(point, replace)
                  }}
                >
                  <Ruler aria-hidden="true" className="size-4 shrink-0" />
                  {t(
                    !ruler.hasPoints
                      ? 'map.ruler.start'
                      : replace
                        ? 'map.ruler.replace'
                        : ruler.closed
                          ? 'map.ruler.openExtend'
                          : 'map.ruler.extend',
                  )}
                </button>
              ))}

            <button
              type="button"
              className={action}
              onClick={() => {
                close()
                openNewTag(point)
              }}
            >
              <MapPinPlus aria-hidden="true" className="size-4 shrink-0" />
              {t('map.locationMenu.newTag')}
            </button>
          </div>
          <div className="pt-1">
            {links.map(({ editor, label, Icon }) => (
              <a
                key={editor}
                className={action + (zoom < 16 ? ' opacity-50 cursor-not-allowed' : '')}
                target="_blank"
                rel="noopener noreferrer"
                aria-disabled={zoom < 16}
                href={
                  zoom >= 16
                    ? `https://www.openstreetmap.org/edit?editor=${editor}#map=18/${coordinates.replace(', ', '/')}`
                    : undefined
                }
                onClick={zoom >= 16 ? close : undefined}
              >
                <Icon aria-hidden="true" className="size-4 shrink-0" />
                <span>
                  {label}
                  {editor === 'remote' && (
                    <span className="block text-xs mt-0.5 text-neutral-600 dark:text-neutral-300">
                      {t('map.locationMenu.remoteHint')}
                    </span>
                  )}
                </span>
                <ExternalLink aria-hidden="true" className="ml-auto size-3.5 shrink-0" />
              </a>
            ))}
            {zoom < 16 && <p className="px-2.5 py-1 text-xs">{t('map.locationMenu.zoomIn')}</p>}
          </div>
        </div>
      </div>
    </div>
  )
}
