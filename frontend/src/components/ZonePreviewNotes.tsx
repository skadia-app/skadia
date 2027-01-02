import { useTranslation } from 'react-i18next'
import Toggle from '@/components/Toggle'
import type { useZonePreview } from '@/hooks/useZonePreview'

interface Props {
  preview: ReturnType<typeof useZonePreview>
  /** The outline is not closed yet. */
  open: boolean
  /** The zone has a saved shape already. */
  stored: boolean
  /** The shape on the map is not saved. */
  changed: boolean
  active: boolean
}

/** The switch for the own trips and what the gray area on the map means. */
export function ZonePreviewNotes({ preview, open, stored, changed, active }: Props) {
  const { t } = useTranslation()
  const { showTrips, tripsLoading, tripsIncomplete, hasOthers, zonesFailed, crossing, otherCrossing } = preview

  const problems = [
    crossing && t('privacyZones.editor.preview.crossing'),
    otherCrossing && t('privacyZones.editor.preview.otherCrossing'),
    tripsIncomplete && t('privacyZones.editor.preview.tripsIncomplete'),
    zonesFailed && t('privacyZones.editor.preview.zonesFailed'),
  ].filter(Boolean)

  const unsaved = stored
    ? changed && active && t('privacyZones.editor.preview.unsavedShape')
    : t('privacyZones.editor.preview.unsavedZone')
  const meaning = [
    open && t('privacyZones.editor.preview.open'),
    ((!open && !crossing) || hasOthers) && t('privacyZones.editor.preview.area'),
    unsaved,
    !active && t('privacyZones.editor.preview.inactive'),
    showTrips && t('privacyZones.editor.preview.trips'),
  ]

  return (
    <div className="space-y-2">
      <div className="flex items-center gap-3">
        <Toggle
          size="sm"
          checked={showTrips}
          onChange={preview.setShowTrips}
          aria-label={t('privacyZones.editor.preview.showTrips')}
        />
        <span className="text-sm text-neutral-700 dark:text-neutral-300">
          {t('privacyZones.editor.preview.showTrips')}
        </span>
        {tripsLoading && (
          <span role="status" className="text-xs text-neutral-400">
            {t('privacyZones.editor.preview.tripsLoading')}
          </span>
        )}
      </div>
      <p className="text-sm text-neutral-500 dark:text-neutral-400">{meaning.filter(Boolean).join(' ')}</p>
      {problems.length > 0 && (
        <div role="status" className="space-y-1 text-sm text-amber-700 dark:text-amber-400">
          {problems.map(problem => (
            <p key={String(problem)}>{problem}</p>
          ))}
        </div>
      )}
    </div>
  )
}
