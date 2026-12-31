import {
  useEffect,
  useEffectEvent,
  useImperativeHandle,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type Ref,
} from 'react'
import { createPortal } from 'react-dom'
import type { Map as MapLibreMap } from '@/lib/maplibre'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { attachDrawing, type DrawingControls, type DrawingFrame } from './drawing'
import { outline, visibleHandles } from './outline'
import type { View, XY } from './projection'
import { sideLengths, type DrawingMode, type Handle, type Selection } from './selection'
import './tourSearchDrawing.css'

export interface DrawingLabels {
  handles: Record<Handle, string>
  radius: (distance: string) => string
  sides: (a: string, b: string, c: string, d: string) => string
}
export type DrawingStatus =
  { kind: 'draw'; mode: DrawingMode; anchored: boolean } | { kind: 'edit'; handle: Handle } | null

interface Props {
  ref?: Ref<DrawingControls>
  map: MapLibreMap
  initialSelection: Selection | null
  labels: DrawingLabels
  onCommit: (selection: Selection) => void
  onInvalid: (mode: Selection['kind']) => void
  onStatus?: (status: DrawingStatus) => void
}

// Consecutive segments share a subpath so the preview dash pattern survives
// adaptive subdivision. Clipped gaps and different world copies stay separate.
function path(view: View, shape: Selection) {
  let previous: XY | undefined
  let d = ''
  for (const [a, b] of outline(view, shape)) {
    if (!previous || a.x !== previous.x || a.y !== previous.y) d += 'M' + a.x + ' ' + a.y
    d += 'L' + b.x + ' ' + b.y
    previous = b
  }
  return d
}

export function Crosshair({ view }: { view: View }) {
  return (
    <g transform={`translate(${view.width / 2} ${view.height / 2})`} strokeLinecap="round">
      <path d="M-14 0h9M5 0h9M0 -14v9M0 5v9M0 0h0" stroke="white" strokeWidth={5} />
      <path d="M-14 0h9M5 0h9M0 -14v9M0 5v9M0 0h0" stroke="#18181B" strokeWidth={2} />
    </g>
  )
}

export function Contour({ view, shape, preview = false }: { view: View; shape: Selection; preview?: boolean }) {
  const d = useMemo(() => path(view, shape), [view, shape])
  return (
    <g fill="none" strokeLinecap="round" strokeLinejoin="round" strokeDasharray={preview ? '6 6' : undefined}>
      <path d={d} stroke="#18181B" strokeWidth={5} />
      <path d={d} stroke="white" strokeWidth={3.5} />
      <path d={d} stroke="currentColor" strokeWidth={2} />
    </g>
  )
}

function Readout({ shape, labels }: { shape: Selection | null; labels: DrawingLabels }) {
  const { formatDistanceCompact } = useUnitFormatters()
  if (!shape || shape.kind === 'viewport') return null
  const meters = (m: number) => formatDistanceCompact(m, 2)
  if (shape.kind === 'circle') return labels.radius(meters(shape.area.radiusM))
  const [a, b, c, d] = sideLengths(shape).map(meters)
  return labels.sides(a, b, c, d)
}

// Mount only for the open tool. Capture the initial selection before the panel
// changes the canvas size. Keep the whole committed selection for a return trip;
// only its area belongs in a search request.
export function TourSearchDrawing({ ref, map, initialSelection, labels, onCommit, onInvalid, onStatus }: Props) {
  const selection = useRef(initialSelection)
  const controls = useRef<DrawingControls | null>(null)
  const [frame, setFrame] = useState<DrawingFrame | null>(null)
  const committed = useEffectEvent(onCommit)
  const invalid = useEffectEvent(onInvalid)
  const report = useEffectEvent((status: DrawingStatus) => onStatus?.(status))
  useLayoutEffect(() => {
    const input = attachDrawing(map, selection.current, {
      render: setFrame,
      commit(next) {
        selection.current = next
        committed(next)
      },
      invalid,
    })
    controls.current = input.controls
    return () => {
      controls.current = null
      input.detach()
    }
  }, [map])
  useImperativeHandle(ref, () => controls.current!, [map])
  const draft = frame?.draft
  useEffect(() => {
    if (!draft) report(null)
    else if (draft.kind === 'edit') report({ kind: 'edit', handle: draft.handle })
    else report({ kind: 'draw', mode: draft.mode, anchored: !!draft.anchor })
  }, [draft])
  if (!frame) return null
  const { view, selection: confirmed, preview, anchor, crosshair } = frame
  const grips = confirmed && !draft ? visibleHandles(view, confirmed) : []
  const moving =
    draft?.kind === 'edit' && preview ? visibleHandles(view, preview).filter(h => h.id === draft.handle) : []
  const value = preview ?? (!draft ? confirmed : null)
  return createPortal(
    <div className="pointer-events-none absolute inset-0 z-[2] overflow-hidden text-accent-DEFAULT">
      <svg className="absolute inset-0 h-full w-full" aria-hidden="true">
        {confirmed && <Contour view={view} shape={confirmed} />}
        {preview && <Contour view={view} shape={preview} preview />}
        {moving.map(({ pixel, offset }) => (
          <circle key={offset} cx={pixel.x} cy={pixel.y} r={6} fill="currentColor" stroke="white" strokeWidth={2} />
        ))}
        {anchor && <circle cx={anchor.x} cy={anchor.y} r={5} fill="currentColor" stroke="white" strokeWidth={2} />}
        {crosshair && <Crosshair view={view} />}
      </svg>
      {grips.map(({ id, pixel, offset }) => (
        <button
          type="button"
          key={id + '@' + offset}
          aria-label={labels.handles[id]}
          className="absolute flex size-8 -translate-x-1/2 -translate-y-1/2 items-center justify-center rounded-full focus-visible:ring-2 focus-visible:ring-accent-DEFAULT focus-visible:ring-offset-2"
          style={{ left: pixel.x, top: pixel.y }}
          onClick={() => controls.current?.edit(id)}
        >
          <span
            className={`size-3.5 border-2 border-white shadow-[0_0_0_1.5px_#18181B] bg-accent-DEFAULT ${id === 'center' ? 'rounded-full' : id === 'radius' ? 'rotate-45' : 'rounded-sm'}`}
          />
        </button>
      ))}
      <output className="absolute top-3 left-1/2 max-w-[85%] -translate-x-1/2 rounded-lg bg-white/95 px-2 py-1 text-center text-xs font-medium tabular-nums text-neutral-800 shadow empty:hidden dark:bg-neutral-900/95 dark:text-neutral-100">
        <Readout shape={value} labels={labels} />
      </output>
    </div>,
    map.getCanvasContainer(),
  )
}
