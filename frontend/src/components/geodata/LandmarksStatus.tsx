// State of the landmark data the route planner computes once over all
// routing tiles: current, outdated or failed (with the failures in a row and
// the next attempt after the backoff).
import { AlertTriangle } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import type { GeoLandmarks } from '@/api/geodata'
import { areaErrorText, formatDateTime } from './geodataLabels'

export default function LandmarksStatus({ landmarks }: { landmarks: GeoLandmarks | null | undefined }) {
  const { t } = useTranslation()
  if (!landmarks) return null

  const label = <span className="font-medium">{t('geodata.landmarks.label')}</span>

  if (landmarks.state === 'failed') {
    const failures = Number(landmarks.error?.params?.failures)
    return (
      <p className="flex items-start gap-1.5 text-xs text-red-700 dark:text-red-400" data-testid="landmarks-status">
        <AlertTriangle size={13} className="mt-0.5 shrink-0" aria-hidden="true" />
        <span>
          {label} {landmarks.error ? areaErrorText(landmarks.error) : t('geodata.landmarks.failed')}
          {failures > 1 && <> {t('geodata.landmarks.failuresInRow', { count: failures })}</>}
          {landmarks.retry_at && <> {t('geodata.landmarks.retryAt', { time: formatDateTime(landmarks.retry_at) })}</>}
        </span>
      </p>
    )
  }

  if (landmarks.outdated) {
    return (
      <p className="flex items-start gap-1.5 text-xs text-amber-700 dark:text-amber-400" data-testid="landmarks-status">
        <AlertTriangle size={13} className="mt-0.5 shrink-0" aria-hidden="true" />
        <span>
          {label} {t('geodata.landmarks.outdated')}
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
