import { apiClient, apiUploadWithProgress } from '@/api/client'
import { scanGarminExport, scanStravaExport, type ImportOptions, type ScanResult } from '@/api/importWizard'

export type ExportImportSource = 'garmin' | 'strava'

/** Items of an import that share a reason, to check or failed; `names` lists some of them. */
export interface ImportReviewNote {
  reason: string
  count: number
  names: string[]
}

/** What became of the items of one kind. */
export interface ImportKindResult {
  kind: string
  created: number
  updated?: number
  skipped: number
  open: number
  failed: number
  failures?: ImportReviewNote[]
  review?: ImportReviewNote[]
}

export interface ExportImportJob {
  id: string
  status: string
  total_modules: number
  completed_modules: number
  current_module: string | null
  started_at: string | null
  completed_at: string | null
  created_at: string
  errors?: string[] | null
  module_results?: ImportKindResult[]
}

function createExportImportApi(source: ExportImportSource, scan: (sourcePath: string) => Promise<ScanResult>) {
  const basePath = `/import/${source}`
  return {
    scan,
    async start(sourcePath: string, modules: string[], options: ImportOptions): Promise<string> {
      const res = await apiClient<{ job_id: string }>(`${basePath}/start`, {
        method: 'POST',
        body: { source_path: sourcePath, modules, options },
      })
      return res.job_id
    },
    fetchJob(jobId: string, signal: AbortSignal): Promise<ExportImportJob> {
      return apiClient<ExportImportJob>(`${basePath}/jobs/${jobId}`, { signal })
    },
    uploadZip(file: File, onUploaded?: () => void): Promise<{ source_path: string; scan_result: ScanResult }> {
      const fd = new FormData()
      fd.append('file', file)
      return apiUploadWithProgress(`${basePath}/upload-zip-scan`, fd, onUploaded)
    },
  }
}

export const exportImportApi = {
  garmin: createExportImportApi('garmin', path => scanGarminExport(path)),
  strava: createExportImportApi('strava', path => scanStravaExport(path)),
}
