import { useState, useEffect } from 'react'
import { useTranslation } from 'react-i18next'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useEnrichmentSettings } from '@/lib/useEnrichmentSettings'
import { fetchGeocodingGap, startGeocodingBackfill } from '@/api/enrichment'
import { ApiError } from '@/api/client'
import { fetchActiveJobs } from '@/api/jobs'
import { useToast } from '@/lib/toast'
import { SettingsSection } from '@/components/ui/SettingsSection'

const GEOCODE_PROVIDER_OPTIONS = [{ value: 'off' }, { value: 'nominatim' }, { value: 'photon' }] as const

type GeocodeProvider = (typeof GEOCODE_PROVIDER_OPTIONS)[number]['value']

const GEOCODE_PLACEHOLDERS: Record<Exclude<GeocodeProvider, 'off'>, string> = {
  nominatim: 'https://nominatim.openstreetmap.org/reverse',
  photon: 'https://photon.komoot.io/reverse',
}

export function GeocodingFallbackSection() {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const { settings, isLoading, isError, mutation } = useEnrichmentSettings()

  const provider: GeocodeProvider = (settings?.geocode_fallback_provider ?? 'off') as GeocodeProvider
  const savedUrl = settings?.geocode_fallback_url ?? ''
  const savedTimeout = settings?.geocode_fallback_timeout_s ?? 5

  const [urlLocal, setUrlLocal] = useState<string | null>(null)
  const [timeoutLocal, setTimeoutLocal] = useState<number | null>(null)

  const urlValue = urlLocal ?? savedUrl
  const timeoutValue = timeoutLocal ?? savedTimeout

  function handleProviderChange(next: GeocodeProvider) {
    if (!settings) return
    if (next === provider) return
    // The server drops the address of the service that is left; say which.
    mutation.mutate(
      { geocode_fallback_provider: next },
      {
        onSuccess: updated => {
          setUrlLocal(null)
          const removed = savedUrl !== '' && !updated.geocode_fallback_url
          addToast({
            type: 'success',
            title: t('settingsPage.geocoding.saved'),
            ...(removed && { message: t('settingsPage.geocoding.urlRemoved', { url: savedUrl }) }),
          })
        },
      },
    )
  }

  function commitUrl() {
    if (!settings) return
    const trimmed = urlValue.trim()
    const nextVal = trimmed === '' ? null : trimmed
    if (nextVal === (savedUrl || null)) {
      setUrlLocal(null)
      return
    }
    mutation.mutate(
      { geocode_fallback_url: nextVal },
      {
        onSuccess: () => {
          setUrlLocal(null)
          addToast({ type: 'success', title: t('settingsPage.geocoding.saved') })
        },
      },
    )
  }

  function commitTimeout() {
    if (!settings) return
    const n = Math.round(timeoutValue)
    if (!Number.isFinite(n) || n < 1 || n > 30) {
      addToast({ type: 'error', title: t('settingsPage.geocoding.invalidTimeout'), duration: 0 })
      setTimeoutLocal(null)
      return
    }
    if (n === savedTimeout) {
      setTimeoutLocal(null)
      return
    }
    mutation.mutate(
      { geocode_fallback_timeout_s: n },
      {
        onSuccess: () => {
          setTimeoutLocal(null)
          addToast({ type: 'success', title: t('settingsPage.geocoding.saved') })
        },
      },
    )
  }

  const showDetails = provider !== 'off'

  return (
    <SettingsSection title={t('settingsPage.geocoding.title')} description={t('settingsPage.geocoding.description')}>
      {isError && <p className="text-sm text-red-500 dark:text-red-400">{t('settingsPage.geocoding.loadFailed')}</p>}

      <div>
        <label
          htmlFor="geocode-provider"
          className="text-sm font-medium text-neutral-700 dark:text-neutral-300 block mb-1"
        >
          {t('settingsPage.geocoding.providerLabel')}
        </label>
        <select
          id="geocode-provider"
          value={provider}
          disabled={!settings || isLoading || mutation.isPending}
          onChange={e => handleProviderChange(e.target.value as GeocodeProvider)}
          className="w-64 px-3 py-1.5 text-sm rounded-lg border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100 disabled:opacity-50 disabled:cursor-not-allowed"
        >
          {GEOCODE_PROVIDER_OPTIONS.map(opt => (
            <option key={opt.value} value={opt.value}>
              {t(`settingsPage.geocoding.providers.${opt.value}`)}
            </option>
          ))}
        </select>
      </div>

      {/* Privacy notice — prominent, directly under the dropdown */}
      <div
        role="note"
        className="rounded-lg border border-amber-200 dark:border-amber-800/60 bg-amber-50 dark:bg-amber-900/20 px-4 py-3 text-sm text-amber-800 dark:text-amber-200"
      >
        {t('settingsPage.geocoding.privacyNotice')}
      </div>

      {showDetails && (
        <div className="pt-4 border-t border-neutral-100 dark:border-neutral-800/60 space-y-4">
          {/* URL override */}
          <div>
            <label
              htmlFor="geocode-url"
              className="text-sm font-medium text-neutral-700 dark:text-neutral-300 block mb-1"
            >
              {t('settingsPage.geocoding.urlLabel')}
            </label>
            <input
              id="geocode-url"
              type="url"
              inputMode="url"
              placeholder={GEOCODE_PLACEHOLDERS[provider as Exclude<GeocodeProvider, 'off'>]}
              value={urlValue}
              disabled={isLoading || mutation.isPending}
              onChange={e => setUrlLocal(e.target.value)}
              onBlur={commitUrl}
              onKeyDown={e => {
                if (e.key === 'Enter') {
                  e.preventDefault()
                  ;(e.target as HTMLInputElement).blur()
                }
              }}
              className="block w-full max-w-md text-sm bg-neutral-50 dark:bg-neutral-900 border border-neutral-300 dark:border-neutral-700 rounded-lg px-3 py-1.5 text-neutral-900 dark:text-neutral-100 focus:ring-2 focus:ring-accent-DEFAULT focus:border-transparent disabled:opacity-50 disabled:cursor-not-allowed"
            />
            <p className="text-xs text-neutral-500 dark:text-neutral-400 mt-1">{t('settingsPage.geocoding.urlHelp')}</p>
          </div>

          {/* Timeout */}
          <div>
            <label
              htmlFor="geocode-timeout"
              className="text-sm font-medium text-neutral-700 dark:text-neutral-300 block mb-1"
            >
              {t('settingsPage.geocoding.timeoutLabel')}
            </label>
            <div className="flex items-center gap-2">
              <input
                id="geocode-timeout"
                type="number"
                min={1}
                max={30}
                step={1}
                value={timeoutValue}
                disabled={isLoading || mutation.isPending}
                onChange={e => setTimeoutLocal(Number(e.target.value))}
                onBlur={commitTimeout}
                onKeyDown={e => {
                  if (e.key === 'Enter') {
                    e.preventDefault()
                    ;(e.target as HTMLInputElement).blur()
                  }
                }}
                className="w-24 text-sm bg-neutral-50 dark:bg-neutral-900 border border-neutral-300 dark:border-neutral-700 rounded-lg px-3 py-1.5 text-neutral-900 dark:text-neutral-100 focus:ring-2 focus:ring-accent-DEFAULT focus:border-transparent disabled:opacity-50 disabled:cursor-not-allowed tabular-nums"
              />
              <span className="text-xs text-neutral-500 dark:text-neutral-400">
                {t('settingsPage.geocoding.timeoutUnit')}
              </span>
            </div>
          </div>

          {/* Backfill historical activities whose start_city is still empty */}
          <GeocodingBackfillBlock />

          {/* Provider-specific notes + common attribution */}
          <div className="text-xs text-neutral-500 dark:text-neutral-400 space-y-1">
            <p>{t(`settingsPage.geocoding.notes.${provider}`)}</p>
            <p>
              {t('settingsPage.geocoding.attribution')} {t(`settingsPage.geocoding.services.${provider}`)}
            </p>
          </div>
        </div>
      )}
    </SettingsSection>
  )
}

/**
 * Online place search: the map search may ask an online service for house
 * numbers, postcodes and places the local map data lacks. Greyed out when
 * the instance turned it off.
 */
export function GeosearchOnlineSection() {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const { settings, isLoading, mutation } = useEnrichmentSettings()
  const available = settings?.geosearch_online_available ?? false
  const enabled = settings?.geosearch_online_enabled ?? false
  const host = settings?.geosearch_online_host ?? ''

  function toggle(next: boolean) {
    if (!settings || next === enabled) return
    mutation.mutate(
      { geosearch_online_enabled: next },
      { onSuccess: () => addToast({ type: 'success', title: t('settingsPage.geosearchOnline.saved') }) },
    )
  }

  return (
    <SettingsSection
      title={t('settingsPage.geosearchOnline.title')}
      description={t('settingsPage.geosearchOnline.description')}
    >
      <label className="flex items-center gap-2 text-sm text-neutral-700 dark:text-neutral-300">
        <input
          type="checkbox"
          checked={available && enabled}
          disabled={!available || isLoading || mutation.isPending}
          onChange={e => toggle(e.target.checked)}
          className="rounded border-neutral-300 dark:border-neutral-600 disabled:opacity-50 disabled:cursor-not-allowed"
        />
        {t('settingsPage.geosearchOnline.toggle')}
      </label>
      {settings && !available && (
        <p className="text-xs text-neutral-500 dark:text-neutral-400">
          {t('settingsPage.geosearchOnline.unavailable')}
        </p>
      )}
      {available && (
        <div
          role="note"
          className="rounded-lg border border-amber-200 dark:border-amber-800/60 bg-amber-50 dark:bg-amber-900/20 px-4 py-3 text-sm text-amber-800 dark:text-amber-200"
        >
          {t('settingsPage.geosearchOnline.privacyNotice', { host })}
        </div>
      )}
    </SettingsSection>
  )
}

/**
 * "Run now" button for activities without start_city.
 *
 * Visible only inside GeocodingFallbackSection, so implicitly only while the
 * provider is active. Job progress polling runs through fetchActiveJobs (the
 * same query key as the global job indicator), with an active 2-second interval
 * while we track a job_id.
 */
function GeocodingBackfillBlock() {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const { addToast } = useToast()

  // staleTime: 5s — generic refetch cadence that catches cases we don't
  // invalidate explicitly (e.g. a new activity imported in another tab).
  // Direct invalidation after a backfill completes still runs via the
  // useEffect below and is immediate regardless of this value.
  const gapQuery = useQuery({
    queryKey: ['geocoding-gap'],
    queryFn: fetchGeocodingGap,
    staleTime: 5_000,
  })

  // Keep the gap count in sync when new activities appear: the user might
  // import a GPS file elsewhere, which would leave the "0 without start_city"
  // label stale and the run-now button disabled until staleTime
  // expires + a refetch trigger fires. There is no dedicated "activity_imported"
  // event bus in the frontend; react-query's queryCache is the next-best signal.
  // We mark geocoding-gap stale whenever any ['activities', …] query settles.
  useEffect(() => {
    const cache = queryClient.getQueryCache()
    const unsubscribe = cache.subscribe(event => {
      if (event.type !== 'updated') return
      const queryKey = event.query.queryKey
      if (!Array.isArray(queryKey) || queryKey[0] !== 'activities') return
      // Only react to settled fetches (success) — ignore loading/error transitions
      // to avoid double-fetches.
      const action = event.action
      if (action.type !== 'success') return
      queryClient.invalidateQueries({ queryKey: ['geocoding-gap'] })
    })
    return unsubscribe
  }, [queryClient])

  // Tracks the specific backfill job we started — distinguishes "my click"
  // from any other geocoding job that might be running (e.g. a parallel tab).
  const [activeJobId, setActiveJobId] = useState<string | null>(null)

  // Poll while a job is tracked. 2s is aggressive enough for a visible bar
  // without hammering the server, and stops as soon as the job finishes.
  const jobsQuery = useQuery({
    queryKey: ['active-jobs'],
    queryFn: fetchActiveJobs,
    refetchInterval: activeJobId ? 2000 : false,
    enabled: activeJobId !== null,
  })

  const trackedJob = activeJobId ? jobsQuery.data?.jobs.find(j => j.id === activeJobId) : undefined

  // When the tracked job completes, clear state + invalidate caches that
  // now show stale city data. Toast type differentiates three outcomes:
  //   - completed           → success
  //   - failed + provider-off reason → warning (user-induced, recoverable)
  //   - failed + other error         → error   (unexpected)
  // The backend's BackgroundJob payload exposes an optional `error` string
  // that is only populated when `status === 'failed'`; ActiveJob doesn't yet
  // declare it in the shared TS type, so we read it via a narrow local cast.
  useEffect(() => {
    if (!trackedJob) return
    if (trackedJob.status !== 'completed' && trackedJob.status !== 'failed') return

    setActiveJobId(null)
    queryClient.invalidateQueries({ queryKey: ['geocoding-gap'] })
    queryClient.invalidateQueries({ queryKey: ['activities'] })

    if (trackedJob.status === 'completed') {
      addToast({ type: 'success', title: t('settingsPage.geocoding.backfill.complete') })
      return
    }

    // The backend encodes well-known failure reasons as a structured prefix
    // on the job's `error` string (e.g. "[provider_disabled] <human text>").
    // Checking the prefix is i18n-stable; the suffix remains a human-readable
    // message for DB inspection and future extension.
    const errorMessage = (trackedJob as { error?: string }).error ?? ''
    const providerOff = errorMessage.startsWith('[provider_disabled]')

    if (providerOff) {
      addToast({
        type: 'warning',
        title: t('settingsPage.geocoding.backfill.abortedProviderOff'),
        message: t('settingsPage.geocoding.backfill.abortedProviderOffMessage'),
      })
    } else {
      addToast({
        type: 'error',
        title: t('settingsPage.geocoding.backfill.failed'),
        message: errorMessage || undefined,
        duration: 0,
      })
    }
  }, [trackedJob, queryClient, addToast])

  const running = activeJobId !== null && trackedJob?.status !== 'completed' && trackedJob?.status !== 'failed'
  const count = gapQuery.data?.count ?? 0

  async function handleStart() {
    try {
      const { job_id, total } = await startGeocodingBackfill()
      setActiveJobId(job_id)
      // Seed the active-jobs cache so the progress bar appears immediately
      // instead of with the next poll about two seconds later, whose list
      // replaces the seed. If the job stream reported the job before this
      // response arrived, its entry stays.
      queryClient.setQueryData<{ jobs: { id: string }[]; pending_enrichments: number } | undefined>(
        ['active-jobs'],
        prev => {
          const seed = {
            id: job_id,
            job_type: 'geocoding_backfill',
            status: 'running' as const,
            progress_current: 0,
            progress_total: total,
            started_at: new Date().toISOString(),
          }
          if (!prev) return { jobs: [seed], pending_enrichments: 0 }
          if (prev.jobs.some(job => job.id === job_id)) return prev
          return { ...prev, jobs: [...prev.jobs, seed] }
        },
      )
    } catch (err) {
      // Structured error_code discriminates user-recoverable conditions from
      // genuine failures. The backend guarantees well-known codes via
      // application/json bodies; see ApiError.json in @/api/client.
      if (err instanceof ApiError && err.json && typeof err.json.error_code === 'string') {
        const code = err.json.error_code
        if (code === 'provider_disabled') {
          addToast({
            type: 'warning',
            title: t('settingsPage.geocoding.backfill.startProviderOff'),
            message: t('settingsPage.geocoding.backfill.startProviderOffMessage'),
          })
          return
        }
        if (code === 'already_running') {
          // Adopt the already-running job so the progress bar reflects it.
          const existingJobId = typeof err.json.job_id === 'string' ? err.json.job_id : ''
          if (existingJobId) {
            setActiveJobId(existingJobId)
          }
          addToast({
            type: 'info',
            title: t('settingsPage.geocoding.backfill.alreadyRunning'),
            message: t('settingsPage.geocoding.backfill.alreadyRunningMessage'),
          })
          return
        }
      }
      const message = err instanceof Error ? err.message : String(err)
      addToast({
        type: 'error',
        title: t('settingsPage.geocoding.backfill.startError'),
        message,
        duration: 0,
      })
    }
  }

  const gapLabel =
    count === 0
      ? t('settingsPage.geocoding.backfill.countZero')
      : count === 1
        ? t('settingsPage.geocoding.backfill.countOne')
        : t('settingsPage.geocoding.backfill.countMany', { count })

  const current = trackedJob?.progress_current ?? 0
  const total = trackedJob?.progress_total ?? 0
  const percent = total > 0 ? Math.min(100, Math.round((current / total) * 100)) : 0

  return (
    <div className="pt-4 border-t border-neutral-100 dark:border-neutral-800/60 space-y-3">
      <div>
        <p className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
          {t('settingsPage.geocoding.backfill.title')}
        </p>
        <p className="text-xs text-neutral-500 dark:text-neutral-400 mt-0.5">
          {t('settingsPage.geocoding.backfill.description')}
        </p>
      </div>

      <div className="flex items-center gap-3 flex-wrap">
        <span className="text-sm tabular-nums text-neutral-700 dark:text-neutral-300">{gapLabel}</span>
        <button
          type="button"
          onClick={handleStart}
          disabled={running || count === 0 || gapQuery.isLoading}
          className="px-3 py-1.5 text-sm font-medium rounded-lg text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:bg-neutral-300 dark:disabled:bg-neutral-700 disabled:text-neutral-500 dark:disabled:text-neutral-400 disabled:cursor-not-allowed transition-colors"
        >
          {running ? t('settingsPage.geocoding.backfill.running') : t('settingsPage.geocoding.backfill.button')}
        </button>
      </div>

      {running && total > 0 && (
        <div className="space-y-1">
          <div className="h-2 rounded-full bg-neutral-200 dark:bg-neutral-800 overflow-hidden">
            <div
              className="h-full bg-accent-DEFAULT transition-[width] duration-300 ease-out"
              style={{ width: `${percent}%` }}
            />
          </div>
          <p className="text-xs text-neutral-500 dark:text-neutral-400 tabular-nums">
            {t('settingsPage.geocoding.backfill.progress', { current, total })}
          </p>
        </div>
      )}
    </div>
  )
}
