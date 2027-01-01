import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { Dictation } from '@/lib/dictation/controller'
import { cn } from '@/lib/utils'
import { Waveform } from './Waveform'

/** So long without any signal means that the microphone is muted. */
const MUTED_MS = 3_000

interface DictationCapsuleProps {
  dictation: Dictation
  onStop: () => void
  className?: string
}

/** What the microphone hears, how long it has listened, and the way to stop it. */
export function DictationCapsule({ dictation, onStop, className }: DictationCapsuleProps) {
  const { t } = useTranslation()
  const { phase } = dictation
  const { seconds, muted } = useRecordingClock(dictation)
  return (
    <span
      className={cn(
        'inline-flex h-8 items-center gap-2 rounded-full border border-neutral-200 bg-white pl-3 text-xs text-neutral-500 dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-400',
        phase === 'recognizing' ? 'pr-3' : 'pr-1',
        className,
      )}
    >
      {muted ? <span role="status">{t('dictation.muted')}</span> : <Waveform dictation={dictation} />}
      {phase === 'recognizing' ? (
        <span aria-hidden="true">{t('dictation.phases.recognizing')}</span>
      ) : (
        <>
          <span aria-hidden="true" className="min-w-7 text-right tabular-nums">
            {Math.floor(seconds / 60)}:{String(seconds % 60).padStart(2, '0')}
          </span>
          <button
            type="button"
            onClick={onStop}
            // The field keeps the focus, so that typing and Ctrl+Z go on working there.
            onMouseDown={e => e.preventDefault()}
            aria-label={t('dictation.stop')}
            title={t('dictation.stop')}
            className="flex size-6 cursor-pointer items-center justify-center rounded-full bg-accent-DEFAULT/15 text-accent-DEFAULT transition-colors hover:bg-accent-DEFAULT/25 focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
          >
            <span aria-hidden="true" className="size-2 rounded-xs bg-current" />
          </button>
        </>
      )}
    </span>
  )
}

function useRecordingClock({ phase, startedAt, meter }: Dictation): { seconds: number; muted: boolean } {
  const [now, setNow] = useState(startedAt)
  useEffect(() => {
    if (phase !== 'recording') return
    const timer = setInterval(() => setNow(Date.now()), 250)
    return () => clearInterval(timer)
  }, [phase])
  return {
    seconds: startedAt > 0 ? Math.max(0, Math.floor((now - startedAt) / 1_000)) : 0,
    muted: phase === 'recording' && now - meter.lastSignal > MUTED_MS,
  }
}
