import { useEffect, useRef, useState, type CSSProperties } from 'react'
import { useTranslation } from 'react-i18next'
import { useBaseMapStyle, type UseBaseMapStyleResult } from '@/hooks/useBaseMapStyle'
import { useGlobalSportSettings } from '@/lib/globalSportSettings'
import * as gl from '@/lib/maplibre'
import { useActivityLayers } from '../useActivityLayers'
import { useMapSurface } from '../useMapSurface'
import { cameraOf, effectiveFilters, type Camera, type Selection, type Side } from './comparison'
import { Divider } from './Divider'
import './compare.css'

// The left map owns every gesture. Keep the last camera across renderer replacements.
function mapPair(initial: Camera) {
  const maps: Partial<Record<Side, gl.Map>> = {}
  let camera = initial
  let resizing = false
  function sync() {
    if (resizing) return
    if (maps.left) camera = cameraOf(maps.left)
    maps.right?.jumpTo(camera)
  }
  function resize() {
    resizing = true
    maps.left?.resize()
    maps.right?.resize()
    resizing = false
    sync()
  }
  function attach(side: Side, map: gl.Map) {
    maps[side] = map
    if (side === 'left') map.on('move', sync)
    resize()
    return () => {
      if (side === 'left') map.off('move', sync)
      delete maps[side]
    }
  }
  return { attach, resize, camera: () => camera }
}
type Pair = ReturnType<typeof mapPair>
type Catalog = UseBaseMapStyleResult
type PaneProps = { side: Side; pair: Pair; data: Selection; userId: string }
const none: string[] = []

function Surface({ side, pair, data, userId, style }: { style: NonNullable<Catalog['style']> } & PaneProps) {
  const { t } = useTranslation()
  const container = useRef<HTMLDivElement>(null)
  const { mapRef, version, failed, incomplete, loading } = useMapSurface({
    container,
    style,
    camera: pair.camera,
    interactive: side === 'left',
    attach: map => {
      map.addControl(new gl.AttributionControl({ compact: true }), side === 'left' ? 'bottom-left' : 'bottom-right')
      if (side === 'left') map.addControl(new gl.NavigationControl(), 'top-left')
      else map.getCanvas().tabIndex = -1
      return pair.attach(side, map)
    },
  })
  const { customColors } = useGlobalSportSettings()
  const filters = effectiveFilters(data)
  const { waitingForTiles } = useActivityLayers({
    mapRef,
    styleVersion: version,
    currentUserId: userId,
    filters: filters ?? data.filters,
    viewMode: filters ? data.mode : 'off',
    highlightedTrackIds: none,
    globalSportColors: customColors,
  })

  const blocked = failed || !version
  const status = failed
    ? 'error'
    : incomplete
      ? 'incomplete'
      : loading || waitingForTiles || !version
        ? 'loading'
        : null
  return (
    <>
      <div className={'comparison-surface ' + side} ref={container} />
      {blocked && <div className={'comparison-curtain ' + side} />}
      {status && <Status side={side} message={t('map.compare.' + status)} />}
    </>
  )
}

function Status({ side, message, fallback }: { side: Side; message: string; fallback?: boolean }) {
  const { t } = useTranslation()
  return (
    <span
      role="status"
      className={
        'pointer-events-none absolute z-5 max-w-[42%] rounded-lg bg-white/95 px-2 py-1 text-xs text-neutral-800 shadow dark:bg-neutral-800 dark:text-white ' +
        (side === 'left' ? 'left-2 [@media(max-height:540px)]:mb-10 ' : 'right-2 ') +
        (fallback ? 'bottom-24' : 'bottom-12')
      }
    >
      {t('map.compare.' + side)} · {message}
    </span>
  )
}

function Pane({ catalog, ...props }: PaneProps & { catalog: Catalog }) {
  const { t } = useTranslation()
  if (!catalog.style || !catalog.styleKey)
    return (
      <>
        <div className={'comparison-curtain ' + props.side} />
        <Status side={props.side} message={t(catalog.isLoading ? 'map.compare.loading' : 'map.compare.error')} />
      </>
    )
  return (
    <>
      <Surface key={catalog.styleKey} {...props} style={catalog.style} />
      {catalog.isFallbackActive && <Status side={props.side} fallback message={t('map.offlineFallback.title')} />}
    </>
  )
}

function SecondMap({ base, ...props }: PaneProps & { base: string }) {
  const catalog = useBaseMapStyle({ selectedKey: base })
  return <Pane {...props} catalog={catalog} />
}

interface Props {
  camera: Camera
  userId: string
  left: Selection
  right: Selection
  base: string
  other: string | null
  choose: () => void
}
export function CompareMaps({ camera, userId, left, right, base, other, choose }: Props) {
  const { t } = useTranslation()
  const [pair] = useState(() => mapPair(camera))
  const [split, setSplit] = useState(50)
  const frame = useRef<HTMLDivElement>(null)
  useEffect(() => {
    const observer = new ResizeObserver(pair.resize)
    observer.observe(frame.current!)
    return () => observer.disconnect()
  }, [pair])
  return (
    <div
      ref={frame}
      className="relative isolate min-h-0 flex-1 overflow-hidden bg-neutral-100 dark:bg-neutral-900"
      style={{ '--split': split + '%' } as CSSProperties}
    >
      <FirstMap
        key={`left-${base}`}
        base={base}
        pair={pair}
        userId={userId}
        data={left}
        side="left"
        shared={other === null ? right : null}
      />
      {other !== null &&
        (other ? (
          <SecondMap key={`right-${other}`} base={other} userId={userId} pair={pair} data={right} side="right" />
        ) : (
          <div className="comparison-curtain right">
            <button
              onClick={choose}
              className="pointer-events-auto cursor-pointer rounded-lg border border-neutral-300 bg-white p-3 text-sm text-neutral-900 shadow"
            >
              {t('map.compare.choose')}
            </button>
          </div>
        ))}
      <Divider value={split} change={setSplit} />
    </div>
  )
}

function FirstMap({ base, shared, ...props }: PaneProps & { base: string; shared: Selection | null }) {
  const catalog = useBaseMapStyle({ selectedKey: base })
  return (
    <>
      <Pane {...props} catalog={catalog} />
      {shared && <Pane {...props} side="right" data={shared} catalog={catalog} />}
    </>
  )
}
