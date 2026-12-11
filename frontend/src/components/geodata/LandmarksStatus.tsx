// State of the landmark data the route planner computes once over all
// routing tiles: current, outdated or failed (with the failures in a row and
// the next attempt after the backoff).
import { AlertTriangle } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import type { GeoLandmarks } from '@/api/geodata'
import { i18n } from '@/i18n/i18n'
import { areaErrorText, formatDateTime } from './geodataLabels'

/**
 * One sentence for failed landmark data: the failures in a row and, after
 * repeated failures, the earliest next attempt (the backoff), so the text
 * never promises "the next run" while the backoff holds it back.
 */
export function landmarkFailureText(landmarks: GeoLandmarks): string {
  const error = landmarks.error
  if (error?.code === 'routing_landmarks_stopped') return i18n.t('geodata.landmarks.stopped')
  if (error && error.code !== 'routing_landmarks_failed') return areaErrorText(error)
  const count = Math.max(1, Number(error?.params?.failures) || 0)
  return landmarks.retry_at
    ? i18n.t('geodata.landmarks.failedRetry', { count, time: formatDateTime(landmarks.retry_at) })
    : i18n.t('geodata.landmarks.failedNext', { count })
}

export default function LandmarksStatus({ landmarks }: { landmarks: GeoLandmarks | null | undefined }) {
  const { t } = useTranslation()
  if (!landmarks) return null

  const label = <span className="font-medium">{t('geodata.landmarks.label')}</span>

  const problem =
    landmarks.state === 'failed'
      ? { tone: 'text-red-700 dark:text-red-400', text: landmarkFailureText(landmarks) }
      : landmarks.outdated
        ? { tone: 'text-amber-700 dark:text-amber-400', text: t('geodata.landmarks.outdated') }
        : null

  if (problem) {
    return (
      <p className={`flex items-start gap-1.5 text-xs ${problem.tone}`} data-testid="landmarks-status">
        <AlertTriangle size={13} className="mt-0.5 shrink-0" aria-hidden="true" />
        <span>
          {label} {problem.text}
        </span>
      </p>
    )
  }

  return (
    <p className="text-xs text-neutral-600 dark:text-neutral-400" data-testid="landmarks-status">
      {label}{' '}
      {landmarks.built_at
        ? t('geodata.landmarks.current', { time: formatDateTime(landmarks.built_at) })
        : t('geodata.landmarks.currentNoTime')}
    </p>
  )
}
