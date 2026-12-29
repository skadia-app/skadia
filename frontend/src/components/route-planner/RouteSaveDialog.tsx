import { gpxSaveMessage } from './gpxSaveMessage'
import { useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { refusalDetail } from '@/api/client'
import { setRouteTags, type PlannedRoute } from '@/api/routes'
import { ModalShell } from '@/components/ui/ModalShell'
import { Spinner } from '@/components/ui/Spinner'
import { gpxMetadataError } from '@/hooks/routePlanner/gpxRoute'
import type { GpxSaveMetadata } from '@/hooks/routePlanner/routePayload'
import { SAVE_TOASTS, type GpxDraftSaveController, type GpxDraftSaveOutcome } from '@/hooks/routePlanner/useRouteSaving'
import { useIsMounted } from '@/hooks/useIsMounted'
import { isSelectableSportTuple } from '@/lib/sportTaxonomy'
import { useToast } from '@/lib/toast'
import RouteMetadataForm, { type RouteMetadataValues } from './RouteMetadataForm'

interface Props {
  initialName?: string
  sportType: string
  subType: string | null
  isElectric: boolean
  /** Saves the planned route with these details. Reports its errors itself. */
  onSave: (details: Partial<PlannedRoute>) => Promise<PlannedRoute>
  /** When active, creates a GPX draft atomically with tags via POST /routes/gpx. */
  gpxSave?: GpxDraftSaveController
  /** Called only when saving succeeded cleanly (including tags on regular routes). */
  onSaved?: () => void
  onClose: () => void
}

type Result = GpxDraftSaveController['result']

function submitMode(result: Result, edited: boolean) {
  if (result?.kind === 'uncertain') return 'retry'
  if (result?.kind === 'duplicate' || (result?.kind === 'changed' && !edited)) return 'copy'
  if (result?.kind === 'failed' && result.code !== 'operation_conflict' && ![400, 413].includes(result.status))
    return 'retry'
  return 'save'
}

function SaveNotice({ result, error }: { result: Result; error: string | null }) {
  const { t } = useTranslation()
  const problem = error ? (gpxSaveMessage(error) ?? 'gpx.save.invalid') : null
  if (problem || result?.kind === 'failed') {
    const tooLarge = result?.kind === 'failed' && result.status === 413
    return (
      <div
        role="alert"
        className="rounded-lg border border-red-200 dark:border-red-800 bg-red-50 dark:bg-red-950/30 px-3 py-2 text-sm text-red-800 dark:text-red-200"
      >
        {t(problem ?? (tooLarge ? 'gpx.save.size' : 'gpx.save.failed'))}
      </div>
    )
  }
  if (!result || result.kind === 'saved') return null
  return (
    <div
      role="status"
      className="rounded-lg border border-amber-200 dark:border-amber-800 bg-amber-50 dark:bg-amber-950/30 px-3 py-2 text-sm text-amber-800 dark:text-amber-200 space-y-1"
    >
      <p>{t(`gpx.save.${result.kind}`)}</p>
      {result.kind === 'changed' && <p className="text-xs">{t('gpx.save.changedDraftNotice')}</p>}
    </div>
  )
}

function initialValues({ initialName, sportType, subType, isElectric, gpxSave }: Props): RouteMetadataValues {
  const previous = gpxSave?.active ? gpxSave.lastMetadata : null
  return {
    name: previous?.name ?? initialName ?? '',
    description: previous?.description ?? '',
    sport_type: previous?.sport_type ?? sportType,
    sub_type: (previous ? previous.sub_type : subType) ?? '',
    is_electric: previous?.is_electric ?? isElectric,
    difficulty: previous?.difficulty ?? '',
    tag_ids: previous?.tag_ids ?? [],
  }
}

/** Asks for the details of a new route and saves it. */
export default function RouteSaveDialog(props: Props) {
  const { onSave, onSaved, onClose } = props
  const gpxSave = props.gpxSave?.active ? props.gpxSave : undefined
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const { addToast, clearGroup } = useToast()

  const [metadata, setMetadata] = useState(() => initialValues(props))
  const [localGpxError, setLocalGpxError] = useState<string | null>(null)
  const [editedAfterChanged, setEditedAfterChanged] = useState(false)

  const reportTagsFailed = (message: string) =>
    addToast({ type: 'error', title: t('routePlanner.save.tagsFailed'), message, duration: 0, group: SAVE_TOASTS })

  const mounted = useIsMounted()
  const [tagsFailed, setTagsFailed] = useState(false)
  const { mutate: saveRegular, isPending: isRegularPending } = useMutation({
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
    },
    onSuccess: () => (onSaved ?? onClose)(),
  })

  const gpxResult = gpxSave?.result
  const isChanged = gpxResult?.kind === 'changed'
  const isPending = gpxSave?.pending ?? isRegularPending
  const mode = submitMode(gpxResult, editedAfterChanged)
  const submitLabel = { save: 'routePlanner.save.save', retry: 'common.retry', copy: 'gpx.save.copy' } as const
  const gpxPayloadMetadata = (): GpxSaveMetadata => ({
    name: metadata.name.trim(),
    description: metadata.description.trim() || null,
    sport_type: metadata.sport_type,
    sub_type: metadata.sub_type || null,
    is_electric: metadata.is_electric,
    difficulty: metadata.difficulty.trim() || null,
    tag_ids: metadata.tag_ids,
  })

  const runGpx = async (action: () => Promise<GpxDraftSaveOutcome>) => {
    setLocalGpxError(null)
    setEditedAfterChanged(false)
    const outcome = await action()
    if (outcome.kind === 'saved') {
      ;(onSaved ?? onClose)()
      return
    }
    if (outcome.kind === 'failed' && outcome.status === 400 && metadata.tag_ids.length) {
      void queryClient.invalidateQueries({ queryKey: ['tags'], exact: true })
    }
    if (outcome.kind === 'invalid') {
      setLocalGpxError(outcome.error)
    }
  }

  const handleMetadataChange = (next: RouteMetadataValues) => {
    setMetadata(next)
    setLocalGpxError(null)
    if (!gpxSave) return
    if (gpxResult?.kind === 'changed') setEditedAfterChanged(true)
    else gpxSave.revise()
  }

  const metadataError = gpxSave ? gpxMetadataError(metadata) : null
  const isValid = gpxSave
    ? metadataError === null
    : metadata.name.trim().length > 0 && isSelectableSportTuple(metadata.sport_type, metadata.sub_type)

  const handleClose = () => {
    if (isPending) return
    if (tagsFailed) {
      // The message about the failure advises to save here once more.
      clearGroup(SAVE_TOASTS)
      reportTagsFailed(t('routePlanner.save.savedWithoutTags'))
    }
    onClose()
  }

  function submit() {
    if (!gpxSave) return saveRegular()
    if (mode === 'retry') return void runGpx(gpxSave.retry)
    if (mode === 'copy') return void runGpx(() => gpxSave.saveCopy(gpxPayloadMetadata()))
    if (gpxResult?.kind === 'failed' || isChanged) gpxSave.revise()
    void runGpx(() => gpxSave.save(gpxPayloadMetadata()))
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

      <div className="flex-1 overflow-y-auto px-6 py-5 space-y-4">
        <fieldset disabled={isPending || gpxResult?.kind === 'uncertain'} className="min-w-0 border-0 p-0 m-0">
          <RouteMetadataForm values={metadata} onChange={handleMetadataChange} />
        </fieldset>

        {gpxSave && metadata.name.trim().length > 0 && metadataError === 'name' && (
          <p role="alert" className="text-xs text-red-700 dark:text-red-300">
            {t('gpx.save.name')}
          </p>
        )}

        <SaveNotice result={gpxResult} error={localGpxError} />
      </div>

      <div className="flex flex-wrap items-center justify-end gap-2 px-6 py-4 border-t border-neutral-200 dark:border-neutral-800 flex-shrink-0">
        <button
          type="button"
          onClick={handleClose}
          disabled={isPending}
          className="px-4 py-2 rounded-lg text-sm font-medium text-neutral-700 dark:text-neutral-300 bg-neutral-100 dark:bg-neutral-800 hover:bg-neutral-200 dark:hover:bg-neutral-700 transition-colors disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer"
        >
          {t(isChanged ? 'gpx.save.continueLocal' : 'routePlanner.save.cancel')}
        </button>

        {isChanged && gpxSave && (
          <button
            type="button"
            disabled={isPending}
            onClick={() => {
              gpxSave.reloadServerRoute(gpxResult.route)
              onClose()
            }}
            className="px-4 py-2 rounded-lg text-sm font-medium border border-neutral-300 dark:border-neutral-600 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer"
          >
            {t('gpx.save.reloadServer')}
          </button>
        )}

        <button
          type="button"
          onClick={submit}
          disabled={isPending || (mode !== 'retry' && !isValid)}
          className="flex items-center gap-2 px-4 py-2 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 transition-colors disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer"
        >
          {isPending && <Spinner className="w-4 h-4" />}
          {t(isPending ? 'routePlanner.save.saving' : submitLabel[mode])}
        </button>
      </div>
    </ModalShell>
  )
}
