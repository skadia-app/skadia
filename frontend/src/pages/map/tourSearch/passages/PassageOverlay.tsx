import { createPortal } from 'react-dom'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { Contour, Crosshair } from '../TourSearchDrawing'
import { links } from '../outline'
import type { View, XY } from '../projection'
import { grips, label } from './controls'
import type { PassageFrame } from './passageDrawing'

// A and B can occupy the same pixel at low zoom. Place the two labels
// on opposite sides, then stack further labels without moving the grips.
function labelPositions(view: View, handles: ReturnType<typeof grips>) {
  const placed: XY[] = []
  function available(x: number, y: number) {
    if (y < 9 || y > view.height - 9) return false
    if (placed.some(p => Math.abs(p.x - x) < 84 && Math.abs(p.y - y) < 18)) return false
    return !handles.some(({ pixel: p }) => Math.abs(p.x - x) < 48 && Math.abs(p.y - y) < 16)
  }
  return handles.map(({ handle, pixel }) => {
    if (handle !== 'center') return null
    const x = Math.max(42, Math.min(view.width - 42, pixel.x))
    for (let d = 20; d < view.height; d += 18) {
      for (const y of [pixel.y - d, pixel.y + d]) {
        if (!available(x, y)) continue
        placed.push({ x, y })
        return { x: x - pixel.x, y: y - pixel.y }
      }
    }
    return { x: x - pixel.x, y: pixel.y < 30 ? 20 : -20 }
  })
}

export function PassageOverlay({ container, frame }: { container: HTMLElement; frame: PassageFrame }) {
  const { formatDistanceCompact } = useUnitFormatters()
  const { view, points, overlaps, crosshair } = frame
  const path = links(
    view,
    points.map(p => p.area.center),
  )
    .map(([a, b]) => 'M' + a.x + ' ' + a.y + 'L' + b.x + ' ' + b.y)
    .join('')
  const handles = grips(view, points)
  const labels = labelPositions(view, handles)
  return createPortal(
    <svg aria-hidden="true" className="pointer-events-none absolute inset-0 z-[2] h-full w-full text-accent-DEFAULT">
      <g fill="none" strokeDasharray="6 6">
        <path d={path} stroke="white" strokeWidth={4} />
        <path d={path} stroke="#18181B" strokeWidth={2} />
      </g>
      {points.map((shape, i) => (
        <g key={i} className={overlaps.has(i) ? 'text-red-600' : undefined}>
          <Contour view={view} shape={shape} />
        </g>
      ))}
      {handles.map(({ index, pixel: { x, y }, offset, handle }, i) => {
        const at = labels[i]
        const invalid = overlaps.has(index)
        return (
          <g
            key={index + '@' + offset + handle}
            transform={`translate(${x} ${y})`}
            className={invalid ? 'text-red-600' : undefined}
          >
            {at ? (
              <>
                <line x2={at.x} y2={at.y} stroke="#18181B" strokeWidth={1.5} />
                <circle r={7} stroke="#18181B" strokeWidth={4} />
                <circle r={7} stroke="white" strokeWidth={2} fill="currentColor" />
                <text
                  x={at.x}
                  y={at.y + 4}
                  textAnchor="middle"
                  fontSize={12}
                  fontWeight={700}
                  stroke="white"
                  strokeWidth={4}
                  strokeLinejoin="round"
                  paintOrder="stroke"
                  fill={invalid ? '#b91c1c' : '#18181B'}
                >
                  {label(index, points.length)}{' '}
                  <tspan fontWeight={500}>{formatDistanceCompact(points[index].area.radiusM, 3)}</tspan>
                </text>
              </>
            ) : (
              <rect
                x={-5}
                y={-5}
                width={10}
                height={10}
                transform="rotate(45)"
                fill="currentColor"
                stroke="white"
                strokeWidth={2}
              />
            )}
          </g>
        )
      })}
      {crosshair && <Crosshair view={view} />}
    </svg>,
    container,
  )
}
