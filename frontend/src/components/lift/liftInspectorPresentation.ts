import type { LiftCandidate, StreamPoint } from '@/api/types'
import { escapeHtml } from '@/lib/html'
import { fmtTimeSeconds } from '@/lib/format'
export function liftColor(c: LiftCandidate): string {
  return CONFIDENCE_COLORS[getConfidenceKey(c)]
}

export function liftLayerRank(c: LiftCandidate): number {
  if (c.source === 'osm') return 0
  if (c.rejected_by_user) return 1
  if (c.confidence === 'medium') return 2
  if (c.confidence === 'bidir') return 3
  return 4
}
export function streamSegmentForLift(streams: StreamPoint[], startedAt: string, endedAt: string): [number, number][] {
  const t0 = new Date(startedAt).getTime()
  const t1 = new Date(endedAt).getTime()
  return streams
    .filter(s => {
      if (s.lat == null || s.lng == null) return false
      const t = new Date(s.time).getTime()
      return t >= t0 && t <= t1
    })
    .map(s => [s.lng!, s.lat!])
}

export const CONFIDENCE_LABEL = {
  osm: 'OSM match',
  high: 'Heuristic (speed + gradient)',
  medium: 'Heuristic (vertical rate)',
  bidir: 'Heuristic (bidirectional)',
  rejected: 'Rejected',
} as const

export const CONFIDENCE_COLORS: Record<keyof typeof CONFIDENCE_LABEL, string> = {
  osm: '#3b82f6',
  high: '#22c55e',
  medium: '#f97316',
  bidir: '#8b5cf6',
  rejected: '#ef4444',
}

export const CONFIDENCE_DESCRIPTIONS: Record<keyof typeof CONFIDENCE_LABEL, string> = {
  osm: 'Geometry match against an OSM lift entry. Counts immediately without review.',
  high: 'Heuristic detector: stable speed plus enough gradient, a clear lift signal from sensor data.',
  medium: 'Heuristic detector without a usable speed signal, recognized by vertical meters per second.',
  bidir:
    'Lift with a U-shaped elevation profile. Bidirectional refers to cable elevation movement, not the user direction.',
  rejected: 'Hidden by soft reject. It is not counted in lifetime stats; restore makes it visible again.',
}

export function getConfidenceKey(c: LiftCandidate): keyof typeof CONFIDENCE_LABEL {
  if (c.rejected_by_user) return 'rejected'
  if (c.source === 'osm') return 'osm'
  if (c.confidence === 'high') return 'high'
  if (c.confidence === 'bidir') return 'bidir'
  return 'medium'
}
export const ENDPOINT_COLOR_START = '#06b6d4'
export const ENDPOINT_COLOR_END = '#ec4899'

export function createEndpointMarkerEl(color: string): HTMLDivElement {
  const el = document.createElement('div')
  el.style.cssText =
    'width: 12px; height: 12px; border-radius: 50%; border: 2px solid #ffffff; ' +
    'box-shadow: 0 1px 3px rgba(0, 0, 0, 0.45); cursor: pointer; transition: transform 120ms ease-out'
  el.style.backgroundColor = color
  el.addEventListener('mouseenter', () => {
    el.style.transform = 'scale(1.4)'
  })
  el.addEventListener('mouseleave', () => {
    el.style.transform = ''
  })
  return el
}

export function buildLiftPopupHTML(
  c: LiftCandidate,
  idLabel: string,
  label: { name?: string; type?: string },
  origin: 'start' | 'end' | 'line',
  text: {
    confidenceLabel: string
    status: string
    start: string
    end: string
    locale: string
    timezone?: string | null
    distance: string
    ascent: string
    descentPart: string
  },
): string {
  const detection = text.confidenceLabel
  const status = text.status
  const heading =
    origin === 'start' ? `${idLabel} · ${text.start}` : origin === 'end' ? `${idLabel} · ${text.end}` : idLabel
  const nameAndType = [label.name, label.type].filter(Boolean).join(' · ')
  return [
    '<div style="font-size:12px; line-height:1.5; min-width:180px;">',
    `  <div style="font-weight:600; color:#171717;">${escapeHtml(heading)}</div>`,
    nameAndType ? `  <div style="color:#525252; margin-bottom:4px;">${escapeHtml(nameAndType)}</div>` : '',
    `  <div style="color:#525252;">${escapeHtml(detection)} · ${escapeHtml(status)}</div>`,
    `  <div style="margin-top:4px; color:#171717;">${escapeHtml(text.distance)} · ${escapeHtml(text.ascent)}${escapeHtml(text.descentPart)}</div>`,
    `  <div style="color:#525252; margin-top:2px;">${escapeHtml(fmtTimeSeconds(c.started_at, text.timezone, text.locale))} → ${escapeHtml(fmtTimeSeconds(c.ended_at, text.timezone, text.locale))} · ${c.duration_s}s</div>`,
    '</div>',
  ].join('\n')
}
