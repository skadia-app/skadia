import { useState } from 'react'
import { createPortal } from 'react-dom'
import { useTranslation } from 'react-i18next'
import { useDiscardProposal, type WorkshopRow } from '@/api/workshop'
import ConfirmModal from '@/components/ConfirmModal'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { partTypeLabel } from '../partPresentation'
import { secondaryClass } from '../controls'
import { awaitsType, ProposalEditor } from '../review/ProposalEditor'
import { ReviewFactEditor, type ReviewFact } from '../review/ReviewFactEditor'
import type { ReviewStart } from '../review/reviewTypes'
import { useRecords } from '../useRecords'
import { nameOf } from '../rows'
import { LoadFailed } from '../readState'

/**
 * Parts the records name for this equipment without proving that they are mounted. They count neither as
 * mounted nor as stock until their mounting, or that they are not mounted, is recorded.
 */
export function UnprovenParts({
  gearId,
  gearName,
  zone,
  onReview,
  onMounting,
  onStart,
}: {
  gearId: string
  gearName: string
  zone: string
  onReview: ReviewStart
  /** Opens the editor that records where a part was. */
  onMounting: (part: WorkshopRow) => void
  /** Opens the common start of the equipment and its parts. */
  onStart: () => void
}) {
  const { t, i18n } = useTranslation()
  const schema = useGearSchema()
  const language = supportedLanguageFrom(i18n.language)
  const [fact, setFact] = useState<ReviewFact>()
  const [proposal, setProposal] = useState<WorkshopRow>()
  const [discard, setDiscard] = useState<WorkshopRow>()
  const parts = useRecords({ view: 'equipment', gear: gearId, mount: 'presumed' }, true, true)
  const removal = useDiscardProposal()
  const rows = parts.view?.items ?? []
  if (parts.failed) return <LoadFailed onRetry={parts.retry} />
  if (!rows.length) return null
  return (
    <section
      aria-label={t('workshop.review.unproven.title')}
      className="rounded-lg border border-neutral-200 px-3 py-2 dark:border-neutral-800"
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h3 className="font-semibold">{t('workshop.review.unproven.title')}</h3>
        <button type="button" className={secondaryClass} onClick={onStart}>
          {t('workshop.review.start.action')}
        </button>
      </div>
      <p className="text-sm text-neutral-600 dark:text-neutral-400">{t('workshop.review.unproven.explain')}</p>
      <ul className="mt-1 divide-y divide-neutral-200 text-sm dark:divide-neutral-800">
        {rows.map(row => (
          <li key={row.target.id} className="flex flex-wrap items-center justify-between gap-2 py-2">
            <div className="min-w-0 wrap-anywhere">
              <p className="font-medium">{nameOf(row)}</p>
              <p className="text-xs text-neutral-600 dark:text-neutral-400">
                {[
                  awaitsType(row)
                    ? t('workshop.review.unproven.unknownType', { text: row.typeKey })
                    : partTypeLabel(schema, row, language),
                  // Tells parts of the same name apart, such as the generations of a chain.
                  ...[row.brand, row.model].filter(value => value && !row.name.includes(value)),
                ].join(' · ')}
              </p>
            </div>
            <div className="flex flex-wrap gap-2">
              {awaitsType(row) ? (
                <>
                  <button type="button" className={secondaryClass} onClick={() => setProposal(row)}>
                    {t('workshop.review.unproven.chooseType')}
                  </button>
                  <button type="button" className={secondaryClass} onClick={() => setDiscard(row)}>
                    {t('workshop.review.unproven.discard')}
                  </button>
                </>
              ) : (
                <>
                  <button type="button" className={secondaryClass} onClick={() => onMounting(row)}>
                    {t('workshop.review.unproven.checkMount')}
                  </button>
                  <button
                    type="button"
                    className={secondaryClass}
                    onClick={() => setFact({ target: row.target, mode: 'status' })}
                  >
                    {t('workshop.review.unproven.notMounted')}
                  </button>
                </>
              )}
            </div>
          </li>
        ))}
      </ul>
      {proposal &&
        createPortal(
          <ProposalEditor
            row={proposal}
            gearName={gearName}
            onClose={() => setProposal(undefined)}
            onReview={onReview}
          />,
          document.body,
        )}
      {fact &&
        createPortal(
          <ReviewFactEditor
            fact={fact}
            row={rows.find(row => row.target.id === fact.target.id)}
            zone={zone}
            onClose={() => setFact(undefined)}
            onReview={onReview}
          />,
          document.body,
        )}
      {discard &&
        createPortal(
          <ConfirmModal
            title={t('workshop.review.unproven.discardTitle', { name: discard.name })}
            message={
              removal.isError
                ? [t('workshop.review.unproven.discardExplain'), t('workshop.review.unproven.discardFailed')]
                : t('workshop.review.unproven.discardExplain')
            }
            confirmLabel={t('workshop.review.unproven.discard')}
            isPending={removal.isPending}
            onConfirm={() => removal.mutate(discard.target.id, { onSuccess: () => setDiscard(undefined) })}
            onClose={() => {
              removal.reset()
              setDiscard(undefined)
            }}
          />,
          document.body,
        )}
    </section>
  )
}
