import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { downloadActivitiesZip, type ExportFormat } from '@/api/activities'
import { apiDownload } from '@/api/client'
import type { Activity } from '@/api/types'
import { useToast } from '@/lib/toast'
import { triggerBlobDownload } from '@/lib/utils'

export function useActivityDownloads(activities: Activity[]) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const [zipLoading, setZipLoading] = useState(false)

  function notifySkipped(count: number) {
    if (count > 0) {
      addToast({ type: 'warning', title: t('activities.export.skippedWarning', { count }), duration: 0 })
    }
  }

  async function handleZipDownload(ids: string[], fmt: ExportFormat = 'original') {
    setZipLoading(true)
    try {
      if (ids.length === 1) {
        const act = activities.find(a => a.id === ids[0])
        if (act && act.sport_type !== 'multisport') {
          // Single non-multisport: direct download, no ZIP wrapper
          const extMap: Record<string, string> = { original: '', gpx: '.gpx', tcx: '.tcx', fit: '.fit', zip: '.zip' }
          const { blob, filename } = await apiDownload(`/activities/${ids[0]}/export?format=${fmt}`)
          triggerBlobDownload(blob, filename ?? `activity${extMap[fmt] ?? ''}`)
        } else {
          // Single multisport: ZIP of all child originals
          notifySkipped(await downloadActivitiesZip(ids, 'original'))
        }
      } else {
        // Multi-select: ZIP with chosen format
        notifySkipped(await downloadActivitiesZip(ids, fmt))
      }
    } catch (err) {
      console.error('Download failed', err)
    } finally {
      setZipLoading(false)
    }
  }

  return { zipLoading, handleZipDownload }
}
