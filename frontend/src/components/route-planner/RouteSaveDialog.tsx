import { useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { refusalDetail } from '@/api/client'
import { setRouteTags, type PlannedRoute } from '@/api/routes'
import { ModalShell } from '@/components/ui/ModalShell'
import { Spinner } from '@/components/ui/Spinner'
import { SAVE_TOASTS } from '@/hooks/routePlanner/useRouteSaving'
import { useIsMounted } from '@/hooks/useIsMounted'
import { isSelectableSportTuple } from '@/lib/sportTaxonomy'
import { useToast } from '@/lib/toast'
import RouteMetadataForm, { type RouteMetadataValues } from './RouteMetadataForm'

interface Props {
  sportType: string
  subType: string | null
  isElectric: boolean
  /** Saves the planned route with these details. Reports its errors itself. */
  onSave: (details: Partial<PlannedRoute>) => Promise<PlannedRoute>
  onClose: () => void
}

/** Asks for the details of a new route and saves it. */
export default function RouteSaveDialog({ sportType, subType, isElectric, onSave, onClose }: Props) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const { addToast, clearGroup } = useToast()

  const [metadata, setMetadata] = useState<RouteMetadataValues>({
    name: '',
    description: '',
    sport_type: sportType,
    sub_type: subType ?? '',
    is_electric: isElectric,
    difficulty: '',
    tag_ids: [],
  })

  const reportTagsFailed = (message: string) =>
    addToast({ type: 'error', title: t('routePlanner.save.tagsFailed'), message, duration: 0, group: SAVE_TOASTS })

  const mounted = useIsMounted()
  const [tagsFailed, setTagsFailed] = useState(false)
  const { mutate: save, isPending } = useMutation({
    mutationFn: async () => {
      setTagsFailed(false)
      const { tag_ids, ...details } = metadata
      const route = await onSave({
        ...details,
        name: details.name.trim(),
        description: details.description.trim() || null,
        sub_type: details.sub_type || null,
        difficulty: details.difficulty.trim() || null,
      })
      try {
        await setRouteTags(route.id, tag_ids)
      } catch (err) {
        // The planner knows the route by now, so saving once more updates it.
        reportTagsFailed(
          mounted.current
            ? (refusalDetail(err) ?? t('routePlanner.save.tagsFailedMessage'))
            : t('routePlanner.save.savedWithoutTags'),
        )
        setTagsFailed(true)
        throw err
      }
      void queryClient.invalidateQueries({ queryKey: ['routes'] })
      void queryClient.invalidateQueries({ queryKey: ['route', route.id] })
    },
    onSuccess: onClose,
  })

  const isValid = metadata.name.trim().length > 0 && isSelectableSportTuple(metadata.sport_type, metadata.sub_type)
  const handleClose = () => {
    if (isPending) return
    if (tagsFailed) {
      // The message about the failure advises to save here once more.
      clearGroup(SAVE_TOASTS)
      reportTagsFailed(t('routePlanner.save.savedWithoutTags'))
    }
    onClose()
  }

  return (
    <ModalShell onClose={handleClose} maxWidth="max-w-lg" className="p-0 flex flex-col max-h-[90vh]">
      <div className="flex items-center justify-between px-6 py-4 border-b border-neutral-200 dark:border-neutral-800 flex-shrink-0">
        <h2 className="text-base font-semibold text-neutral-900 dark:text-neutral-100">
          {t('routePlanner.save.title')}
        </h2>
        <button
          type="button"
          onClick={handleClose}
          disabled={isPending}
          className="text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-200 transition-colors disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer"
          aria-label={t('routePlanner.save.close')}
        >
          <X className="w-5 h-5" aria-hidden="true" />
        </button>
      </div>

      <div className="flex-1 overflow-y-auto px-6 py-5">
        <RouteMetadataForm values={metadata} onChange={setMetadata} />
      </div>

      <div className="flex items-center justify-end gap-3 px-6 py-4 border-t border-neutral-200 dark:border-neutral-800 flex-shrink-0">
        <button
          type="button"
          onClick={handleClose}
          disabled={isPending}
          className="px-4 py-2 rounded-lg text-sm font-medium text-neutral-700 dark:text-neutral-300 bg-neutral-100 dark:bg-neutral-800 hover:bg-neutral-200 dark:hover:bg-neutral-700 transition-colors disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer"
        >
          {t('routePlanner.save.cancel')}
        </button>
        <button
          type="button"
          onClick={() => save()}
          disabled={isPending || !isValid}
          className="flex items-center gap-2 px-4 py-2 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 transition-colors disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer"
        >
          {isPending && <Spinner className="w-4 h-4" />}
          {isPending ? t('routePlanner.save.saving') : t('routePlanner.save.save')}
        </button>
      </div>
    </ModalShell>
  )
}
