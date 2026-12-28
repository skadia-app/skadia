import type { RefObject } from 'react'
import SharedScaleLegend from '@/components/shared/scale-legend/ScaleLegend'

interface Props {
  kind: Parameters<typeof SharedScaleLegend>[0]['kind']
  hasUnknownVf?: boolean
  legendRef?: RefObject<HTMLDivElement | null>
  bottomOffsetPx?: number
}

export default function ScaleLegend({ kind, hasUnknownVf, legendRef, bottomOffsetPx = 0 }: Props) {
  if (!kind) return null
  return (
    <div
      ref={legendRef}
      className="absolute right-4 z-10 max-w-[calc(100%-2rem)] overflow-auto [&>div]:static"
      style={{
        bottom: `calc(var(--map-controls-bottom, 1rem) + ${bottomOffsetPx}px)`,
        maxHeight: `calc(100% - var(--map-controls-bottom, 1rem) - ${bottomOffsetPx}px - 1rem)`,
      }}
    >
      <SharedScaleLegend kind={kind} hasUnknownVf={hasUnknownVf} />
    </div>
  )
}
