import { useTranslation } from 'react-i18next'
import type { ServiceEvent, WorkshopRow } from '@/api/workshop'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { mutedClass } from '../controls'
import { WorkshopDialog } from '../WorkshopDialog'
import type { StartReview } from '../WorkshopConfirmation'
import type { useWorkshopLinks } from '../workshopLinks'
import { anchorDrifts } from '../activityAnchors'
import { CorrectionDialog } from './CorrectionDialog'
import { positionLabels } from '../positionLabels'
import type { HistoryEdit } from './types'
import { useCorrectionRecords } from './useCorrectionRecords'

/** The history's correction of the work that an entry of the maintenance log belongs to. */
export function OperationCorrection({
  event,
  mode,
  rows,
  zone,
  links,
  start,
  onClose,
}: Pick<HistoryEdit, 'mode'> & {
  event: ServiceEvent
  rows: readonly WorkshopRow[]
  zone: string
  links: ReturnType<typeof useWorkshopLinks>
  start: StartReview
  onClose: () => void
}) {
  const { t, i18n } = useTranslation()
  const schema = useGearSchema()
  const { kind, id } = event.target
  const { context, anchors, dialog } = useCorrectionRecords(
    { view: 'history', [kind === 'gear' ? 'gear' : 'part']: id, mount: 'period' },
    {},
    true,
  )
  const operation = context?.operations.find(item => item.id === event.operationId)
  if (!operation)
    return (
      <WorkshopDialog
        title={t(`workshop.history.correction.${mode === 'cancel' ? 'cancelTitle' : 'editTitle'}`)}
        onClose={onClose}
      >
        {dialog.editorReady ? (
          <p role="alert" className={mutedClass}>
            {t('workshop.history.route.missing')}
          </p>
        ) : (
          dialog.editorReadState
        )}
      </WorkshopDialog>
    )
  const titles: Record<string, string> = { ...anchors?.activityTitles, ...context?.activityTitles }
  return (
    <CorrectionDialog
      {...dialog}
      editor={{ operation, mode }}
      operations={context?.operations ?? []}
      drifts={anchorDrifts(context?.anchorIssues ?? [])}
      rows={rows}
      zone={zone}
      positionLabel={positionLabels(rows, schema, supportedLanguageFrom(i18n.language))}
      activityLabel={id => titles[id]}
      measurementSeries={context?.measurementSeries}
      onTargetSelect={links.openTarget}
      onActivitySelect={links.reviewLinks.onActivity}
      onReview={(changes, done) => start(changes, done, context?.revision)}
      onClose={onClose}
    />
  )
}
