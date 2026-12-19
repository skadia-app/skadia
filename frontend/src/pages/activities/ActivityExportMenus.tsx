import { useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { TFunction } from 'i18next'
import type { ExportFormat } from '@/api/activities'
import { apiDownload } from '@/api/client'
import { useClickOutside } from '@/hooks/useClickOutside'
import { triggerBlobDownload } from '@/lib/utils'

// Export submenu for a single activity.
function exportFormats(t: TFunction, originalFormat?: string | null): [ExportFormat, string][] {
  return [
    [
      'original',
      originalFormat
        ? t('activityActions.export.downloadOriginalFormat', { format: originalFormat.toUpperCase() })
        : t('activityActions.export.downloadOriginal'),
    ],
    ['gpx', t('activityActions.export.exportAsCorrected', { format: 'GPX' })],
    ['tcx', t('activityActions.export.exportAsCorrected', { format: 'TCX' })],
    ['fit', t('activityActions.export.exportAsCorrected', { format: 'FIT' })],
  ]
}

export function ExportSubMenu({
  activityId,
  sportType,
  originalFormat,
  onClose,
}: {
  activityId: string
  sportType: string
  originalFormat?: string | null
  onClose: () => void
}) {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  const isMultisport = sportType === 'multisport'

  const handleExport = async (format: ExportFormat) => {
    try {
      const { blob, filename } = await apiDownload(`/activities/${activityId}/export?format=${format}`)
      triggerBlobDownload(blob, filename || `activity.${format}`)
      onClose()
    } catch (error) {
      console.error('Export failed:', error)
    }
  }

  const formats: [ExportFormat, string][] = isMultisport
    ? [['zip', `ZIP (${t('activities.export.originalFiles')})`]]
    : exportFormats(t, originalFormat)

  return (
    <div className="relative" onMouseEnter={() => setOpen(true)} onMouseLeave={() => setOpen(false)}>
      <button className="w-full text-left px-3 py-2 text-sm flex items-center justify-between gap-2 text-neutral-700 dark:text-neutral-200 hover:bg-neutral-100 dark:hover:bg-neutral-700 transition-colors cursor-pointer">
        <span className="flex items-center gap-2">
          <svg
            className="w-3.5 h-3.5 text-neutral-400"
            fill="none"
            viewBox="0 0 24 24"
            stroke="currentColor"
            strokeWidth={2}
          >
            <path
              strokeLinecap="round"
              strokeLinejoin="round"
              d="M4 16v1a3 3 0 003 3h10a3 3 0 003-3v-1m-4-4l-4 4m0 0l-4-4m4 4V4"
            />
          </svg>
          {t('activities.export.label')}
        </span>
        <svg className="w-3 h-3 text-neutral-400" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2}>
          <path strokeLinecap="round" strokeLinejoin="round" d="M9 5l7 7-7 7" />
        </svg>
      </button>
      {open && (
        <div className="absolute left-full top-0 ml-1 bg-white dark:bg-neutral-800 border border-neutral-200 dark:border-neutral-700 rounded-lg shadow-lg min-w-[160px] z-50 py-1">
          {formats.map(([fmt, label]) => (
            <button
              key={fmt}
              onClick={() => handleExport(fmt)}
              className="w-full text-left block px-3 py-2 text-sm text-neutral-700 dark:text-neutral-200 hover:bg-neutral-50 dark:hover:bg-neutral-700 transition-colors cursor-pointer"
            >
              {label}
            </button>
          ))}
        </div>
      )}
    </div>
  )
}

// ZIP entry in the multi-select context menu.
export function ZipSubMenu({
  ids,
  onZip,
  onClose,
  zipLoading,
}: {
  ids: string[]
  onZip: (ids: string[], format: ExportFormat) => void
  onClose: () => void
  zipLoading: boolean
}) {
  const { t } = useTranslation()
  return (
    <button
      disabled={zipLoading}
      onClick={() => {
        onZip(ids, 'original')
        onClose()
      }}
      className="w-full text-left px-3 py-2 text-sm flex items-center gap-2 text-neutral-700 dark:text-neutral-200 hover:bg-neutral-100 dark:hover:bg-neutral-700 transition-colors cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
    >
      <svg
        className="w-3.5 h-3.5 text-neutral-400"
        fill="none"
        viewBox="0 0 24 24"
        stroke="currentColor"
        strokeWidth={2}
      >
        <path
          strokeLinecap="round"
          strokeLinejoin="round"
          d="M4 16v1a3 3 0 003 3h10a3 3 0 003-3v-1m-4-4l-4 4m0 0l-4-4m4 4V4"
        />
      </svg>
      {zipLoading ? t('activities.export.loading') : t('activities.export.originalFilesZip')}
    </button>
  )
}

// ZIP button / format dropdown for the bulk action bar.
export function ZipDropdown({
  ids,
  loading,
  onDownload,
  showFormats,
  originalFormat,
}: {
  ids: string[]
  loading: boolean
  onDownload: (ids: string[], format: ExportFormat) => void
  showFormats: boolean
  originalFormat?: string | null
}) {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  const ref = useRef<HTMLDivElement>(null)

  useClickOutside(ref, () => setOpen(false), open)

  if (!showFormats) {
    return (
      <button
        onClick={() => onDownload(ids, 'original')}
        disabled={loading}
        className="text-xs px-3 py-1.5 rounded-lg border border-neutral-200 dark:border-neutral-700 hover:bg-neutral-50 dark:hover:bg-neutral-800 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
      >
        {loading ? t('activities.export.loading') : t('activities.export.download')}
      </button>
    )
  }

  return (
    <div ref={ref} className="relative">
      <button
        onClick={() => setOpen(prev => !prev)}
        disabled={loading}
        className="text-xs px-3 py-1.5 rounded-lg border border-neutral-200 dark:border-neutral-700 hover:bg-neutral-50 dark:hover:bg-neutral-800 cursor-pointer flex items-center gap-1 disabled:opacity-50 disabled:cursor-not-allowed"
      >
        {loading ? t('activities.export.loading') : t('activities.export.download')}
        <svg className="w-3 h-3 text-neutral-400" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2}>
          <path strokeLinecap="round" strokeLinejoin="round" d="M19 9l-7 7-7-7" />
        </svg>
      </button>
      {open && (
        <div className="absolute bottom-full mb-1 left-0 bg-white dark:bg-neutral-800 border border-neutral-200 dark:border-neutral-700 rounded-lg shadow-lg min-w-[120px] z-30 py-1">
          {exportFormats(t, originalFormat).map(([fmt, label]) => (
            <button
              key={fmt}
              onClick={() => {
                onDownload(ids, fmt)
                setOpen(false)
              }}
              className="w-full text-left px-3 py-2 text-xs text-neutral-700 dark:text-neutral-200 hover:bg-neutral-50 dark:hover:bg-neutral-700 transition-colors cursor-pointer"
            >
              {label}
            </button>
          ))}
        </div>
      )}
    </div>
  )
}
