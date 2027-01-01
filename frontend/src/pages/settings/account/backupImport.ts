import type { TFunction } from 'i18next'
import type { DataImportStatus } from '@/api/auth'
import { importReasonLabel } from '@/lib/importDiagnostics'

export interface ImportResult {
  imported: number
  skipped: number
  errors: string[]
  /** What the import left out or changed, for example layers beyond the limit. */
  warnings?: string[]
  workshopNotice?: boolean
}

export interface MultipartManifestPart {
  name: string
  role?: string
  sha256?: string
  size_bytes?: number
}

export interface MultipartManifest {
  format_version?: number
  multipart?: boolean
  parts?: MultipartManifestPart[]
  [key: string]: unknown
}

export const webImportPartLimitBytes = 4 * 1024 * 1024 * 1024
interface TranslationFn {
  (key: string): string
  (key: string, options: Record<string, unknown>): string
}

/** Explains a failed import by its error, or generically without one. */
export function formatDataImportFailure(status: DataImportStatus, t: TranslationFn): string {
  return status.error ?? t('account.dataImport.failedGeneric')
}

const uploadFailureReasons = new Map([
  ['upload_stalled', 'upload stalled'],
  ['upload_expired', 'upload unavailable'],
])

/** Explains why a backup did not arrive, or undefined if there is nothing to add to the title. */
export function formatDataImportUploadFailure(error: unknown, t: TFunction): string | undefined {
  // The account API puts its error code into the message.
  const reason = error instanceof Error ? uploadFailureReasons.get(error.message) : undefined
  return reason ? importReasonLabel(reason, t) : undefined
}

export function formatDataImportProgressMessage(status: DataImportStatus, t: TranslationFn): string | null {
  const phaseName = status.phase_name ?? status.metadata?.phase_name
  const phase = status.phase ?? status.metadata?.phase

  switch (phaseName) {
    case 'files':
      return t('account.dataImport.progress.files')
    case 'profile':
      return t('account.dataImport.progress.profile')
    case 'activities':
      return t('account.dataImport.progress.activities')
    case 'health':
      return t('account.dataImport.progress.health')
    default:
      break
  }

  if (typeof phase === 'number') {
    switch (phase) {
      case 5:
        return t('account.dataImport.progress.activities')
      case 6:
        return t('account.dataImport.progress.activityData')
      case 7:
        return t('account.dataImport.progress.health')
      case 8:
        return t('account.dataImport.progress.references')
      case 9:
        return t('account.dataImport.progress.jsonReferences')
      case 10:
        return t('account.dataImport.progress.enrichment')
      default:
        return t('account.dataImport.progress.phase', { phase })
    }
  }

  if (
    typeof status.entities_imported === 'number' ||
    typeof status.entities_skipped === 'number' ||
    typeof status.entities_failed === 'number'
  ) {
    return t('account.dataImport.progress.data')
  }

  return null
}

export function parseImportResult(status: DataImportStatus): ImportResult {
  return { ...importCounts(status), warnings: status.warnings ?? [], workshopNotice: !!status.workshop_notice }
}

function importCounts(status: DataImportStatus): ImportResult {
  // The backend encodes final counts in metadata.message as JSON or
  // falls back to a plain message. We attempt a best-effort parse.
  if (
    typeof status.entities_imported === 'number' ||
    typeof status.entities_skipped === 'number' ||
    typeof status.entities_failed === 'number'
  ) {
    return {
      imported: status.entities_imported ?? 0,
      skipped: status.entities_skipped ?? 0,
      errors: status.error ? [status.error] : [],
    }
  }
  const msg = status.metadata?.message ?? status.message ?? ''
  try {
    const parsed = JSON.parse(msg) as Partial<ImportResult>
    return {
      imported: parsed.imported ?? 0,
      skipped: parsed.skipped ?? 0,
      errors: Array.isArray(parsed.errors) ? parsed.errors : [],
    }
  } catch {
    return { imported: 0, skipped: 0, errors: status.error ? [status.error] : [] }
  }
}
