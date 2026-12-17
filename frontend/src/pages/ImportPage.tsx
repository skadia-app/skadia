import { useState, useEffect, Suspense, lazy } from 'react'
import { useSearchParams } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { apiClient, apiUploadWithProgress } from '@/api/client'
import type { ScanResult, ImportOptions } from '@/api/importWizard'
import { fetchImportQueueCount } from '@/api/importQueue'
import { getCapabilities } from '@/api/routes'
import { ExportImportPanel } from './import/ExportImportPanel'
import type { ImportJob } from './import/ExportImportProgress'
import { KomootImportPanel } from './import/KomootImportPanel'

export {
  importCategoryLabel,
  importConflictStrategyOptions,
  importCurrentModuleLabel,
  importFoundLabel,
  importJobStatusLabel,
  komootAvailabilityText,
  komootCompletionLog,
  komootPhaseLabel,
  komootProgressLabel,
  type KomootImportSelection,
} from './import/importLabels'

const ImportQueueTab = lazy(() => import('@/components/ImportQueueTab'))

// ---------------------------------------------------------------------------
// API helpers — Garmin
// ---------------------------------------------------------------------------

async function startGarminImportJob(sourcePath: string, modules: string[], options: ImportOptions): Promise<string> {
  const res = await apiClient<{ job_id: string }>('/import/garmin/start', {
    method: 'POST',
    body: { source_path: sourcePath, modules, options },
  })
  return res.job_id
}

async function getGarminImportJob(jobId: string, signal: AbortSignal): Promise<ImportJob> {
  return apiClient<ImportJob>(`/import/garmin/jobs/${jobId}`, { signal })
}

async function uploadGarminZIPScan(
  file: File,
  onUploaded?: () => void,
): Promise<{ source_path: string; scan_result: ScanResult }> {
  const fd = new FormData()
  fd.append('file', file)
  return apiUploadWithProgress('/import/garmin/upload-zip-scan', fd, onUploaded)
}

// ---------------------------------------------------------------------------
// API helpers — Strava
// ---------------------------------------------------------------------------

async function startStravaImportJob(sourcePath: string, modules: string[], options: ImportOptions): Promise<string> {
  const res = await apiClient<{ job_id: string }>('/import/strava/start', {
    method: 'POST',
    body: { source_path: sourcePath, modules, options },
  })
  return res.job_id
}

async function getStravaImportJob(jobId: string, signal: AbortSignal): Promise<ImportJob> {
  return apiClient<ImportJob>(`/import/strava/jobs/${jobId}`, { signal })
}

async function uploadStravaZIPScan(
  file: File,
  onUploaded?: () => void,
): Promise<{ source_path: string; scan_result: ScanResult }> {
  const fd = new FormData()
  fd.append('file', file)
  return apiUploadWithProgress('/import/strava/upload-zip-scan', fd, onUploaded)
}

// ---------------------------------------------------------------------------
// Default prefill paths
// ---------------------------------------------------------------------------

const DEFAULT_GARMIN_PATH = ''
const DEFAULT_STRAVA_PATH = ''

// ---------------------------------------------------------------------------
// Main page with tabs
// ---------------------------------------------------------------------------

export type ImportSource = 'garmin' | 'strava' | 'komoot'
type TabId = ImportSource | 'queue'

export function ImportSourcePanel({ source }: { source: ImportSource }) {
  const { t } = useTranslation()
  const { data: capabilities, isPending: capsLoading } = useQuery({
    queryKey: ['capabilities'],
    queryFn: getCapabilities,
    staleTime: 30_000,
  })
  const pathImportEnabled = capabilities?.import_path_enabled ?? false

  if (source === 'garmin') {
    return (
      <ExportImportPanel
        platform="garmin"
        defaultPath={DEFAULT_GARMIN_PATH}
        dirLabel={t('importsPage.sources.garmin.dirLabel')}
        dirHint={t('importsPage.sources.garmin.dirHint')}
        dirPlaceholder={t('importsPage.sources.garmin.dirPlaceholder')}
        startFn={startGarminImportJob}
        pollFn={getGarminImportJob}
        scanZipFn={uploadGarminZIPScan}
        pathImportEnabled={pathImportEnabled}
        capsLoading={capsLoading}
      />
    )
  }

  if (source === 'strava') {
    return (
      <ExportImportPanel
        platform="strava"
        defaultPath={DEFAULT_STRAVA_PATH}
        dirLabel={t('importsPage.sources.strava.dirLabel')}
        dirHint={t('importsPage.sources.strava.dirHint')}
        dirPlaceholder={t('importsPage.sources.strava.dirPlaceholder')}
        startFn={startStravaImportJob}
        pollFn={getStravaImportJob}
        scanZipFn={uploadStravaZIPScan}
        pathImportEnabled={pathImportEnabled}
        capsLoading={capsLoading}
      />
    )
  }

  return <KomootImportPanel />
}

export default function ImportPage() {
  const { t } = useTranslation()
  const [searchParams] = useSearchParams()
  const tabParam = searchParams.get('tab')
  const [activeTab, setActiveTab] = useState<TabId>(
    (['garmin', 'strava', 'komoot', 'queue'].includes(tabParam ?? '') ? tabParam : 'garmin') as TabId,
  )

  // Sync tab when URL query param changes (e.g. from ImportHub navigation)
  useEffect(() => {
    if (tabParam && ['garmin', 'strava', 'komoot', 'queue'].includes(tabParam)) {
      setActiveTab(tabParam as TabId)
    }
  }, [tabParam])

  // Queue count for badge
  const { data: queueCount = 0 } = useQuery({
    queryKey: ['import-queue-count'],
    queryFn: fetchImportQueueCount,
    staleTime: 30_000,
    retry: false,
  })

  return (
    <div className="max-w-3xl mx-auto space-y-8 py-6 px-4">
      <div>
        <h1 className="text-2xl font-semibold text-neutral-900 dark:text-neutral-100">{t('importsPage.title')}</h1>
        <p className="mt-1 text-sm text-neutral-500 dark:text-neutral-400">{t('importsPage.description')}</p>
      </div>

      {/* Tab bar */}
      <div className="flex gap-1 border-b border-neutral-200 dark:border-neutral-800">
        {(['garmin', 'strava', 'komoot', 'queue'] as TabId[]).map(tabId => (
          <button
            key={tabId}
            onClick={() => setActiveTab(tabId)}
            className={`cursor-pointer relative px-4 py-2 text-sm font-medium border-b-2 transition-colors -mb-px ${
              activeTab === tabId
                ? 'border-accent-DEFAULT text-accent-DEFAULT'
                : 'border-transparent text-neutral-500 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-100'
            }`}
          >
            {tabId === 'garmin' && 'Garmin'}
            {tabId === 'strava' && 'Strava'}
            {tabId === 'komoot' && 'Komoot'}
            {tabId === 'queue' && (
              <span className="flex items-center gap-1.5">
                {t('importsPage.tabs.queue')}
                {queueCount > 0 && (
                  <span className="inline-flex items-center justify-center w-4 h-4 rounded-full bg-orange-500 text-white text-[10px] font-bold leading-none">
                    {queueCount > 9 ? '9+' : queueCount}
                  </span>
                )}
              </span>
            )}
          </button>
        ))}
      </div>

      {/* Tab content — panels are always mounted to preserve state during tab switches */}
      <div className={activeTab !== 'garmin' ? 'hidden' : ''}>
        <ImportSourcePanel source="garmin" />
      </div>

      <div className={activeTab !== 'strava' ? 'hidden' : ''}>
        <ImportSourcePanel source="strava" />
      </div>

      <div className={activeTab !== 'komoot' ? 'hidden' : ''}>
        <ImportSourcePanel source="komoot" />
      </div>

      {activeTab === 'queue' && (
        <Suspense
          fallback={
            <div className="flex items-center justify-center py-12 text-neutral-400 text-sm">
              {t('importsPage.loading')}
            </div>
          }
        >
          <ImportQueueTab />
        </Suspense>
      )}
    </div>
  )
}
