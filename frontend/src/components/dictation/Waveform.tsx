import { useEffect, useRef } from 'react'
import type { Dictation, Phase } from '@/lib/dictation/controller'

const WIDTH = 72
const HEIGHT = 20
const BAR = 2
const STEP = 4
const BARS = Math.ceil(WIDTH / STEP) + 1
/** Below this, a bar counts as silence and is a calm grey dot. */
const SOUND = 0.12
/** Reduced motion: at most four changes a second. */
const CALM_MS = 250
/** The levels that come in between two of these changes. */
const CALM_LEVELS = 4

interface Bar {
  x: number
  /** From 0 to 1. */
  height: number
}

/** The loudness of the microphone as fine lines that run from right to left. */
export function Waveform({ dictation }: { dictation: Dictation }) {
  const canvasRef = useRef<HTMLCanvasElement>(null)
  const { phase, meter } = dictation

  useEffect(() => {
    const canvas = canvasRef.current
    const context = canvas?.getContext('2d')
    if (!canvas || !context) return
    const scale = window.devicePixelRatio || 1
    canvas.width = WIDTH * scale
    canvas.height = HEIGHT * scale
    const calm = window.matchMedia?.('(prefers-reduced-motion: reduce)').matches ?? false
    let levels = meter.levels
    let changedAt = 0
    let drawnAt = -CALM_MS
    let frame = requestAnimationFrame(function draw(now) {
      frame = requestAnimationFrame(draw)
      if (calm && now - drawnAt < CALM_MS) return
      drawnAt = now
      if (levels !== meter.levels) {
        levels = meter.levels
        changedAt = now
      }
      const heard = phase === 'recording' ? levels : []
      const bars = calm ? stillBars(heard) : movingBars(phase, heard, now, changedAt)
      context.setTransform(scale, 0, 0, scale, 0, 0)
      paint(context, bars, getComputedStyle(canvas).color)
    })
    return () => cancelAnimationFrame(frame)
  }, [phase, meter])

  return (
    <span aria-hidden="true" className="flex text-neutral-400 dark:text-neutral-500">
      <canvas ref={canvasRef} style={{ width: WIDTH, height: HEIGHT }} className="block text-accent-DEFAULT" />
    </span>
  )
}

function movingBars(phase: Phase, levels: number[], now: number, changedAt: number): Bar[] {
  if (phase === 'recording') return runningBars(levels, Math.min(1, (now - changedAt) / 75))
  return waitingBars(now, phase === 'recognizing')
}

/** The newest bar grows in at the right while the others move on. */
function runningBars(levels: number[], progress: number): Bar[] {
  return Array.from({ length: BARS }, (_, i) => ({
    x: WIDTH - BAR / 2 - (i + progress - 1) * STEP,
    height: (levels.at(-1 - i) ?? 0) * (i === 0 ? progress : 1),
  }))
}

function waitingBars(now: number, working: boolean): Bar[] {
  return Array.from({ length: BARS }, (_, i) => ({
    x: WIDTH - BAR / 2 - i * STEP,
    height: working ? 0.2 + 0.18 * Math.sin(now / 320 + i * 0.5) : 0,
  }))
}

function stillBars(levels: number[]): Bar[] {
  const level = Math.max(0, ...levels.slice(-CALM_LEVELS))
  return Array.from({ length: BARS }, (_, i) => ({
    x: WIDTH - BAR / 2 - i * STEP,
    height: level * (0.55 + 0.45 * Math.abs(Math.sin(i * 1.7))),
  }))
}

function paint(context: CanvasRenderingContext2D, bars: Bar[], accent: string) {
  const quiet = getComputedStyle(context.canvas.parentElement ?? context.canvas).color
  context.clearRect(0, 0, WIDTH, HEIGHT)
  for (const { x, height } of bars) {
    if (x < 0 || x > WIDTH) continue
    const length = Math.max(BAR, height * HEIGHT)
    context.globalAlpha = Math.min(1, x / (WIDTH * 0.4))
    context.fillStyle = height > SOUND ? accent : quiet
    context.beginPath()
    context.roundRect(x - BAR / 2, (HEIGHT - length) / 2, BAR, length, BAR / 2)
    context.fill()
  }
}
