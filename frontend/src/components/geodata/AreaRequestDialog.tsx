// "Region anfragen": a user asks the admins of this server for a region.
// The user draws the rectangle, picks the functions and may leave a note;
// the admins decide. The rectangle and the note are visible to admins only.
import { useId, useMemo, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { X } from 'lucide-react'
import { ModalShell } from '@/components/ui/ModalShell'
import { useToast } from '@/lib/toast'
import { useCapabilities } from '@/hooks/useCapabilities'
import { featureConfigured } from '@/lib/deploymentCapabilities'
import {
  GEODATA_AVAILABLE_AREAS_KEY,
  GEODATA_REQUESTS_KEY,
  GEO_BBOX_API_ERRORS,
  GEO_FEATURES,
  GEO_FEATURE_CAPABILITY,
  GEO_REQUEST_NOTE_MAX,
  type GeoBBox,
  type GeoFeature,
  createGeoAreaRequest,
  fetchAvailableGeoAreas,
  geodataApiErrorCode,
  geodataApiErrorDetails,
  sortFeatures,
  withRequirements,
} from '@/api/geodata'
import { FeatureList, rectangleAwareErrorText } from './AreaDialog'
import BBoxPicker, { validateBBox } from './BBoxPicker'
import { areaRequestErrorText } from './areaRequestLabels'
import { areaName } from './geodataLabels'

/**
 * Largest rectangle the picker accepts when the server named no limit: the
 * bound of the setting `geodata.max_bbox_sq_deg`. A refusal teaches the
 * dialog the current limit.
 */
export const REQUEST_PICKER_MAX_SQ_DEG = 400

const inputClass =
  'w-full rounded-md border border-neutral-300 dark:border-neutral-700 bg-white dark:bg-neutral-900 px-2 py-1.5 text-sm text-neutral-900 dark:text-neutral-100'

export interface AreaRequestDialogProps {
  /** Most pending requests a user may have (shown in the limit error). */
  maxPending: number
  /** Largest rectangle the server accepts, in square degrees (`max_bbox_sq_deg` of the request list). */
  maxSqDeg: number
  onClose: () => void
}

export default function AreaRequestDialog({ maxPending, maxSqDeg: serverMaxSqDeg, onClose }: AreaRequestDialogProps) {
  const { t, i18n } = useTranslation()
  const { addToast } = useToast()
  const queryClient = useQueryClient()
  const titleId = useId()
  const noteId = useId()
  const noteHintId = useId()
  const { data: caps } = useCapabilities()

  const offered = useMemo(() => GEO_FEATURES.filter(f => featureConfigured(caps, GEO_FEATURE_CAPABILITY[f])), [caps])
  const [bbox, setBBox] = useState<GeoBBox | null>(null)
  // Analyses (map and elevation data) are what most requests are for.
  const [picked, setPicked] = useState<GeoFeature[] | null>(null)
  const features: GeoFeature[] =
    picked ?? sortFeatures((['osm_data', 'elevation'] as const).filter(f => offered.includes(f)))
  const [note, setNote] = useState('')
  const [maxSqDeg, setMaxSqDeg] = useState(serverMaxSqDeg > 0 ? serverMaxSqDeg : REQUEST_PICKER_MAX_SQ_DEG)
  const [submitError, setSubmitError] = useState<string | null>(null)

  // Outlines of the existing areas help to see what is missing.
  const { data: available } = useQuery({ queryKey: GEODATA_AVAILABLE_AREAS_KEY, queryFn: fetchAvailableGeoAreas })
  const outlines = (available ?? []).flatMap((a, i) =>
    a.cells ? [{ id: String(i), label: areaName(a), bbox: a.cells }] : [],
  )

  const send = useMutation({
    mutationFn: () => {
      if (!bbox) throw new Error('no rectangle')
      const trimmed = note.trim()
      return createGeoAreaRequest({ kind: 'bbox', bbox, features, ...(trimmed ? { note: trimmed } : {}) })
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: GEODATA_REQUESTS_KEY })
      addToast({
        type: 'success',
        title: t('geodata.requests.dialog.sent'),
        message: t('geodata.requests.dialog.sentMessage'),
      })
      onClose()
    },
    onError: err => {
      const code = geodataApiErrorCode(err)
      if (code === GEO_BBOX_API_ERRORS.bboxInvalid) {
        // The server names its limit (an admin may have changed it since the
        // list was read): the picker enforces it from now on.
        const max = geodataApiErrorDetails(err)?.max_sq_deg
        if (typeof max === 'number' && max > 0) setMaxSqDeg(max)
        setSubmitError(rectangleAwareErrorText(err, bbox, i18n.language || 'de'))
        return
      }
      // The limit, the switch or the list may have changed: show the current state.
      queryClient.invalidateQueries({ queryKey: GEODATA_REQUESTS_KEY })
      setSubmitError(areaRequestErrorText(err, maxPending))
    },
  })

  const rectangleOk = bbox !== null && validateBBox(bbox, maxSqDeg) === null
  const canSend = rectangleOk && features.length > 0 && !send.isPending

  function toggleFeature(f: GeoFeature, checked: boolean) {
    setPicked(withRequirements(checked ? [...features, f] : features.filter(x => x !== f)))
  }

  return (
    <ModalShell onClose={onClose} maxWidth="max-w-2xl" ariaLabelledBy={titleId} className="w-[95vw]">
      <div className="flex max-h-[85vh] flex-col gap-4">
        <div className="flex items-start justify-between gap-3">
          <h2 id={titleId} className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
            {t('geodata.requests.dialog.title')}
          </h2>
          <button
            type="button"
            onClick={onClose}
            aria-label={t('common.close')}
            className="rounded p-1 text-neutral-400 hover:text-neutral-700 dark:hover:text-neutral-200 cursor-pointer"
          >
            <X size={16} aria-hidden="true" />
          </button>
        </div>

        <div className="space-y-5 overflow-y-auto pr-1">
          <p className="text-sm text-neutral-600 dark:text-neutral-300">{t('geodata.requests.dialog.intro')}</p>

          <BBoxPicker value={bbox} onChange={setBBox} areas={outlines} maxSqDeg={maxSqDeg} />

          <fieldset className="space-y-2">
            <legend className="text-sm font-medium text-neutral-800 dark:text-neutral-200 mb-2">
              {t('geodata.dialog.features')}
            </legend>
            <FeatureList listed={offered} selected={features} offered={offered} onToggle={toggleFeature} />
          </fieldset>

          <div className="space-y-1">
            <label htmlFor={noteId} className="block text-sm font-medium text-neutral-800 dark:text-neutral-200">
              {t('geodata.requests.dialog.note')}
            </label>
            <textarea
              id={noteId}
              rows={3}
              maxLength={GEO_REQUEST_NOTE_MAX}
              value={note}
              onChange={e => setNote(e.target.value)}
              aria-describedby={noteHintId}
              placeholder={t('geodata.requests.dialog.notePlaceholder')}
              className={inputClass}
            />
            <p id={noteHintId} className="text-xs text-neutral-500 dark:text-neutral-400">
              {t('geodata.requests.dialog.noteHint')}
            </p>
          </div>

          {submitError && (
            <p role="alert" className="text-sm text-red-700 dark:text-red-400">
              {submitError}
            </p>
          )}
        </div>

        <div className="flex justify-end gap-2 border-t border-neutral-200 dark:border-neutral-800 pt-3">
          <button
            type="button"
            onClick={onClose}
            className="cursor-pointer rounded-lg border border-neutral-300 dark:border-neutral-600 px-4 py-2 text-sm text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800"
          >
            {t('common.cancel')}
          </button>
          <button
            type="button"
            disabled={!canSend}
            onClick={() => {
              setSubmitError(null)
              send.mutate()
            }}
            className="cursor-pointer rounded-lg bg-accent-DEFAULT px-4 py-2 text-sm font-medium text-white hover:bg-accent-600 disabled:cursor-not-allowed disabled:opacity-50"
          >
            {t('geodata.requests.dialog.submit')}
          </button>
        </div>
      </div>
    </ModalShell>
  )
}
