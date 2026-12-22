import { useCallback, useEffect, useEffectEvent } from 'react'
import type { TimeStep } from '@/lib/wmsTime'

/** How long each time stays in view. */
export const FRAME_MS = 500

export interface Played {
  times: TimeStep[]
  /** The value of the first one shown. */
  from: string
}

interface PlaybackState {
  /** What is played at the moment. */
  played: Played | null
  setPlayed: (played: Played | null) => void
  time: TimeStep | null
  /** The time in view, which is the former one while the images of `time` are loading. */
  inView: string | undefined
  /** The service has no images for `time`. */
  failed: boolean
  onChange: (time: TimeStep) => void
}

/**
 * Shows times one after another. The next one is requested only when the last
 * one is in view, so a slow service gets no more requests than it can answer.
 * Ends when the service fails and when the page goes to the background.
 */
export function useTimePlayback({ played, setPlayed, time, inView, failed, onChange }: PlaybackState) {
  const playing = played !== null
  const stop = useCallback(() => setPlayed(null), [setPlayed])

  /** Goes through the times once, from the chosen one or, at the end and without one, from the first. */
  function play(times: TimeStep[]) {
    const at = times.findIndex(({ value }) => value === time?.value)
    const first = times[at < times.length - 1 ? Math.max(at, 0) : 0]
    if (!first) return
    setPlayed({ times, from: first.value })
    onChange(first)
  }

  const advance = useEffectEvent(() => {
    const next = played?.times[played.times.findIndex(({ value }) => value === time?.value) + 1]
    if (next) onChange(next)
    else stop()
  })

  const ready = playing && inView === time?.value
  // The user may play on from a time without images.
  const ended = ready && failed && inView !== played.from
  useEffect(() => {
    if (!ready) return
    const timer = setTimeout(ended ? stop : advance, ended ? 0 : FRAME_MS)
    return () => clearTimeout(timer)
  }, [ready, ended, inView, stop])

  useEffect(() => {
    if (!playing) return
    const pause = () => {
      if (document.visibilityState === 'hidden') stop()
    }
    document.addEventListener('visibilitychange', pause)
    return () => document.removeEventListener('visibilitychange', pause)
  }, [playing, stop])

  return { play, stop }
}
