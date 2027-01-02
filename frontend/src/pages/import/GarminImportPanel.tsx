import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { ChevronRight } from 'lucide-react'
import { GarminConnectionPanel } from '@/components/garmin/GarminConnectionPanel'
import { cn } from '@/lib/utils'
import { ExportImportPanel } from './ExportImportPanel'

/** The own Garmin account, and below it the import of an export archive. */
export function GarminImportPanel(props: { pathImportEnabled: boolean; capsLoading: boolean; jobId?: string }) {
  const { t } = useTranslation()
  const contentId = useId()
  const [archiveOpen, setArchiveOpen] = useState(false)
  return (
    <div className="space-y-4">
      <GarminConnectionPanel place="import" />
      <section className="space-y-4">
        <button
          type="button"
          aria-expanded={archiveOpen}
          aria-controls={contentId}
          onClick={() => setArchiveOpen(!archiveOpen)}
          className="flex w-full cursor-pointer items-start gap-3 rounded-xl border border-neutral-200 px-6 py-4 text-left transition-colors hover:border-neutral-300 dark:border-neutral-800 dark:hover:border-neutral-700"
        >
          <ChevronRight
            className={cn('mt-0.5 h-4 w-4 shrink-0 transition-transform', archiveOpen && 'rotate-90')}
            aria-hidden="true"
          />
          <span>
            <span className="block text-sm font-medium text-neutral-900 dark:text-neutral-100">
              {t('garminConnection.archive.title')}
            </span>
            <span className="mt-0.5 block text-sm text-neutral-500 dark:text-neutral-400">
              {t('garminConnection.archive.hint')}
            </span>
          </span>
        </button>
        {/* Stays mounted: it finds an import that still runs. */}
        <div id={contentId} className={archiveOpen ? undefined : 'hidden'}>
          <ExportImportPanel platform="garmin" {...props} onImporting={() => setArchiveOpen(true)} />
        </div>
      </section>
    </div>
  )
}
