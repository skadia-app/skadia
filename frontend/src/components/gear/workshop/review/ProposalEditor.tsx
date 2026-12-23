import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import SearchableEnumInput from '@/components/gear/inputs/SearchableEnumInput'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { partTypeOptions } from '../editor/catalog'
import { CareForm } from '../controls'
import { reviewChange } from './reviewModel'
import type { ReviewStart } from './reviewTypes'
import type { WorkshopRow } from '@/api/workshop'
import { WorkshopDialog } from '../WorkshopDialog'

/** Whether an imported part waits for its part type, so that it cannot be confirmed as it is. */
export function awaitsType(row: WorkshopRow) {
  return row.review === 'pending_review' && row.target.kind === 'part' && !!row.today.presumedGearId
}

/** Confirms an imported part with the part type the account chooses for its original text. */
export function ProposalEditor({
  row,
  gearName,
  onClose,
  onReview,
}: {
  row: WorkshopRow
  gearName?: string
  onClose: () => void
  onReview: ReviewStart
}) {
  const { t, i18n } = useTranslation()
  const schema = useGearSchema()
  const language = supportedLanguageFrom(i18n.language)
  const field = useId()
  const types = partTypeOptions(schema, language, t, row.typeKey)
  const [typeKey, setTypeKey] = useState(types.some(type => type.key === row.typeKey) ? row.typeKey : '')
  return (
    <WorkshopDialog title={t('workshop.review.unproven.typeTitle', { name: row.name })} onClose={onClose}>
      <CareForm
        problem={typeKey ? undefined : t('workshop.editor.errors.type')}
        onClose={onClose}
        onSubmit={event => {
          event.preventDefault()
          if (!typeKey) return
          onReview(
            [reviewChange('approve', row.target, { identity: { typeKey, condition: 'used', approveProposal: true } })],
            onClose,
          )
        }}
      >
        <p className="text-sm text-neutral-600 dark:text-neutral-400">
          {t('workshop.review.unproven.original', { text: row.typeKey })}
        </p>
        <div className="space-y-1 text-sm font-medium">
          <label htmlFor={field}>{t('gearPages.form.type')}</label>
          <SearchableEnumInput
            id={field}
            options={types}
            value={typeKey}
            placeholder={t('gearPages.form.searchType')}
            onChange={setTypeKey}
            compact
          />
        </div>
        {gearName && (
          <p className="text-sm text-neutral-600 dark:text-neutral-400">
            {t('workshop.review.unproven.afterType', { gear: gearName })}
          </p>
        )}
      </CareForm>
    </WorkshopDialog>
  )
}
