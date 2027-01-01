import { useEffect } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { fetchHRVToday, fetchReadiness, type HRVToday, type ReadinessResponse } from '@/api/analytics'
import { dayIn } from '@/lib/accountDay'
import { fmtNumber } from '@/lib/format'
import { useAccountToday, useUser } from '@/providers/UserProvider'
import { Row, Rows } from './Row'
import { Section } from './Section'
import { failedSources, SourceErrors } from './SectionError'

const HOUR_MS = 60 * 60 * 1000
/** After this age a request starts a new calculation. */
const READINESS_EXPIRES_MS = 6 * HOUR_MS
const ASK_AGAIN_AFTER_S = [20, 60, 120]

/** Whether the server calculates a new value at the moment. */
function calculating(readiness: ReadinessResponse | undefined, askedAt: number): boolean {
  if (!readiness) return false
  return (
    readiness.refusal_reason === 'service_unavailable' ||
    !!readiness.degraded ||
    (!readiness.refused && askedAt - Date.parse(readiness.computed_at) > READINESS_EXPIRES_MS)
  )
}

function useReadiness() {
  const query = useQuery({ queryKey: ['analytics', 'readiness'], queryFn: fetchReadiness, staleTime: 5 * 60_000 })
  const { data, dataUpdatedAt, refetch } = query
  const waiting = calculating(data, dataUpdatedAt)

  useEffect(() => {
    if (!waiting) return
    const timers = ASK_AGAIN_AFTER_S.map(seconds => setTimeout(() => void refetch(), seconds * 1000))
    return () => timers.forEach(clearTimeout)
  }, [waiting, refetch])

  return query
}

/** The readiness of today and the HRV of the last days, or nothing. */
export function Today() {
  const { t } = useTranslation()
  const today = useAccountToday()
  const { timezone } = useUser()
  const readiness = useReadiness()
  const hrv = useQuery({ queryKey: ['analytics', 'hrv-today'], queryFn: fetchHRVToday, staleTime: 5 * 60_000 })

  const current =
    readiness.data &&
    !readiness.data.refused &&
    !readiness.data.degraded &&
    readiness.data.score !== null &&
    readiness.data.level !== null &&
    dayIn(new Date(readiness.data.computed_at), timezone) === today
      ? { score: readiness.data.score, level: readiness.data.level }
      : null
  const mean = hrv.data?.mean_ms ?? null
  const failed = failedSources([
    { name: 'readiness', query: readiness },
    { name: 'hrv', query: hrv },
  ])
  if (!current && mean === null && !failed.length) return null

  return (
    <Section title={t('dashboardPage.today')}>
      <Rows>
        {current && (
          <Row
            to="/analytics/insights"
            title={t('analyticsReadiness.title')}
            value={`${fmtNumber(current.score)}, ${t(`analyticsReadiness.levels.${current.level}`)}`}
          />
        )}
        {mean !== null && (
          <Row
            to="/analytics/health"
            title={t('dashboardPage.hrv')}
            detail={compareHRV(mean, hrv.data!, t)}
            value={`${fmtNumber(Math.round(mean))} ms`}
          />
        )}
      </Rows>
      <SourceErrors sources={failed} />
    </Section>
  )
}

function compareHRV(mean: number, { baseline_ms }: HRVToday, t: ReturnType<typeof useTranslation>['t']) {
  if (baseline_ms === null) return undefined
  // Both rounded, so that the difference fits the value next to it.
  const difference = Math.round(mean) - Math.round(baseline_ms)
  if (difference === 0) return t('dashboardPage.hrvNormal')
  return t(difference > 0 ? 'dashboardPage.hrvAbove' : 'dashboardPage.hrvBelow', { value: Math.abs(difference) })
}
