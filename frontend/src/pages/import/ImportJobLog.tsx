import { useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { FALLBACK_LANGUAGE } from '@/i18n/languages'
import { formatTimestamp } from './importLabels'

export interface ImportLogEntry {
  timestamp: Date
  message: string
  kind: 'info' | 'error' | 'completed'
}

const MAX_LOG_ENTRIES = 200

export function useImportJobLog() {
  const [log, setLog] = useState<ImportLogEntry[]>([])

  function appendLog(message: string, kind: ImportLogEntry['kind'] = 'info') {
    setLog(prev => {
      const next = [...prev, { timestamp: new Date(), message, kind }]
      return next.length > MAX_LOG_ENTRIES ? next.slice(-MAX_LOG_ENTRIES) : next
    })
  }

  return { log, appendLog, clearLog: () => setLog([]) }
}

export function ImportJobLog({ log, compact = false }: { log: ImportLogEntry[]; compact?: boolean }) {
  const { t, i18n } = useTranslation()
  const endRef = useRef<HTMLDivElement | null>(null)
  useEffect(() => {
    endRef.current?.scrollIntoView({ behavior: 'smooth' })
  }, [log])

  if (log.length === 0) return null

  return (
    <div
      className={`rounded-lg bg-neutral-900 border border-neutral-800 p-3 ${compact ? 'h-40' : 'h-48'} overflow-y-auto font-mono text-xs leading-relaxed`}
      aria-label={t('importsPage.log.label')}
    >
      {log.map((entry, i) => (
        <div key={i} className="flex gap-3">
          <span className="shrink-0 text-neutral-500 select-none">
            {formatTimestamp(entry.timestamp, i18n.resolvedLanguage ?? i18n.language ?? FALLBACK_LANGUAGE)}
          </span>
          <span
            className={
              entry.kind === 'error'
                ? 'text-red-400'
                : entry.kind === 'completed'
                  ? 'text-green-400'
                  : 'text-neutral-200'
            }
          >
            {entry.message}
          </span>
        </div>
      ))}
      <div ref={endRef} />
    </div>
  )
}
