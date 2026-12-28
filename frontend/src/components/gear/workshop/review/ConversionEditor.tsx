import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { gearSchemaLabel, isRemovedType } from '@/lib/gearSchemaHelpers'
import { useGearSchema } from '@/lib/gearSchema'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { isType } from '../editor/catalog'
import { formatWorkshopTotal } from '../format'
import { partStatusLabels, recordedTypeLabel } from '../partPresentation'
import { secondaryClass, inputClass, CareForm } from '../controls'
import { readingMetrics, usageMetricLabels } from '@/lib/gearUsageMetrics'
import { conversionBatch, reviewMountProblem } from './reviewModel'
import { confirmed, nameOf } from '../rows'
import { ReviewMountFields, type ReviewMountDraft } from './ReviewInputs'
import type { ReviewCenterProps, ReviewConversionInput } from './reviewTypes'
import type { WorkshopRow } from '@/api/workshop'
import { WorkshopDialog } from '../WorkshopDialog'

export function ConversionEditor({
  source,
  inventory,
  zone,
  onClose,
  onReview,
  onGear,
  onPart,
}: { source: WorkshopRow; inventory: readonly WorkshopRow[]; zone: string; onClose: () => void } & Pick<
  ReviewCenterProps,
  'onReview' | 'onGear' | 'onPart'
>) {
  const { t, i18n } = useTranslation()
  const schema = useGearSchema()
  const language = supportedLanguageFrom(i18n.language)
  const title = useId()
  const [action, setAction] = useState<ReviewConversionInput['action']>('keep')
  const [typeKey, setTypeKey] = useState('')
  const [partId, setPartId] = useState('')
  const [confirmIdentity, setConfirmIdentity] = useState(false)
  const [mounts, setMounts] = useState<ReviewMountDraft[]>([])
  const eligible = inventory.filter(
    part => part.target.kind === 'part' && confirmed(part) && isType(schema, part, source.typeKey),
  )
  const target = eligible.find(part => part.target.id === partId)
  const part = action === 'link' && target ? target : { typeKey: source.typeKey, attributes: source.attributes }
  const modes: ReviewConversionInput['action'][] =
    source.classification === 'componentOnly' ? ['keep', 'convert', 'link'] : ['keep']
  function findProblem() {
    if (action === 'keep') return typeKey ? undefined : 'workshop.review.problems.gearType'
    if (action === 'link' && !target)
      return eligible.length ? 'workshop.review.problems.destination' : 'workshop.review.conversion.noTargets'
    if (action === 'link' && !confirmIdentity) return 'workshop.review.problems.sameIdentity'
    return reviewMountProblem(mounts, schema, part)
  }
  const problem = findProblem()

  function updateMount(value: ReviewMountDraft) {
    setMounts(previous => previous.map(mount => (mount.key === value.key ? value : mount)))
  }
  return (
    <WorkshopDialog
      title={t('workshop.review.conversion.title', { name: source.name })}
      maxWidth="max-w-3xl"
      onClose={onClose}
    >
      <p className="text-sm text-neutral-600 dark:text-neutral-400">{t('workshop.review.conversion.explain')}</p>
      <CareForm
        problem={problem && t(problem)}
        closeLabel={t('workshop.review.later')}
        onClose={onClose}
        onSubmit={event => {
          event.preventDefault()
          if (problem) return
          const input =
            action === 'keep'
              ? { action, typeKey }
              : { action, ...(action === 'link' ? { partId, confirmIdentity } : {}) }
          onReview(conversionBatch(source.target, input, action === 'keep' ? [] : mounts), onClose)
        }}
      >
        <div className="grid gap-2 sm:grid-cols-2">
          <SourceSummary
            row={source}
            title={t('workshop.review.conversion.source')}
            onOpen={onGear && (() => onGear(source.target.id))}
          />
          {action === 'link' && target && (
            <SourceSummary
              row={target}
              title={t('workshop.review.conversion.destination')}
              onOpen={onPart && (() => onPart(target.target.id))}
            />
          )}
        </div>
        <fieldset className="space-y-1.5 rounded-lg border border-neutral-200 p-3 dark:border-neutral-800">
          <legend className="px-1 text-sm font-semibold">{t('workshop.review.conversion.choice')}</legend>
          {modes.map(mode => (
            <label key={mode} className="flex items-baseline gap-2 text-sm">
              <input
                type="radio"
                name={title}
                checked={mode === action}
                className="accent-accent-DEFAULT"
                onChange={() => {
                  setAction(mode)
                  setMounts([])
                }}
              />
              {t(`workshop.review.conversion.${mode}`)}
            </label>
          ))}
        </fieldset>
        {action === 'keep' && (
          <label className="grid gap-1 text-sm font-medium">
            {t('workshop.review.conversion.gearType')}
            <select className={inputClass} value={typeKey} onChange={event => setTypeKey(event.target.value)}>
              <option value="">{t('workshop.review.select')}</option>
              {schema.gearTypes
                .filter(type => !isRemovedType(type) && !schema.componentTypes?.some(item => item.key === type.key))
                .map(type => (
                  <option value={type.key} key={type.key}>
                    {gearSchemaLabel(type, language)}
                  </option>
                ))}
            </select>
          </label>
        )}
        {action === 'link' && (
          <div className="space-y-2">
            <label className="grid gap-1 text-sm font-medium">
              {t('workshop.review.conversion.destination')}
              <select
                className={inputClass}
                value={partId}
                onChange={event => {
                  setPartId(event.target.value)
                  setConfirmIdentity(false)
                  setMounts([])
                }}
              >
                <option value="">{t('workshop.review.select')}</option>
                {eligible.map(part => (
                  <option value={part.target.id} key={part.target.id}>
                    {nameOf(part)}
                  </option>
                ))}
              </select>
            </label>
            {target && (
              <label className="flex items-baseline gap-2 text-sm">
                <input
                  type="checkbox"
                  checked={confirmIdentity}
                  onChange={event => setConfirmIdentity(event.target.checked)}
                  className="accent-accent-DEFAULT"
                />
                {t('workshop.review.conversion.sameIdentity')}
              </label>
            )}
          </div>
        )}
        {action !== 'keep' && (action === 'convert' || target) && (
          <fieldset className="space-y-2 rounded-lg border border-neutral-200 p-3 dark:border-neutral-800">
            <legend className="px-1 text-sm font-semibold">{t('workshop.review.conversion.mounts')}</legend>
            <p className="text-xs text-neutral-600 dark:text-neutral-400">
              {t('workshop.review.conversion.mountExplanation', { zone })}
            </p>
            {mounts.map(mount => (
              <div key={mount.key} className="space-y-2 border-b border-neutral-200 py-2 dark:border-neutral-800">
                <ReviewMountFields
                  mount={mount}
                  inventory={inventory}
                  part={part}
                  zone={zone}
                  sourceId={source.target.id}
                  onChange={updateMount}
                />
                <button
                  type="button"
                  className={secondaryClass}
                  onClick={() => setMounts(previous => previous.filter(item => item.key !== mount.key))}
                >
                  {t('workshop.review.conversion.removeMount')}
                </button>
              </div>
            ))}
            <button
              type="button"
              className={secondaryClass}
              onClick={() =>
                setMounts(previous => [
                  ...previous,
                  { key: crypto.randomUUID(), gearId: '', slot: '', from: '', hasEnd: false },
                ])
              }
            >
              {t('workshop.review.conversion.addMount')}
            </button>
          </fieldset>
        )}
      </CareForm>
    </WorkshopDialog>
  )
}

function SourceSummary({ row, onOpen, title }: { row: WorkshopRow; onOpen?: () => void; title: string }) {
  const { t, i18n } = useTranslation()
  const type = recordedTypeLabel(useGearSchema(), row, supportedLanguageFrom(i18n.language))
  const units = useUnitFormatters()
  return (
    <div className="min-w-0 space-y-1 rounded-lg border border-neutral-200 p-3 text-xs dark:border-neutral-800">
      <p className="font-medium text-neutral-600 dark:text-neutral-400">{title}</p>
      <p className="wrap-anywhere text-sm font-semibold">{nameOf(row)}</p>
      <p>{[type, t(partStatusLabels[row.today.state])].filter(Boolean).join(' · ')}</p>
      <dl className="flex flex-wrap gap-2 tabular-nums">
        {readingMetrics
          .filter(metric => row.lifetime[metric])
          .map(metric => (
            <div key={metric}>
              <dt className="text-neutral-600 dark:text-neutral-400">{t(usageMetricLabels[metric])}</dt>
              <dd className="font-medium">{formatWorkshopTotal(metric, row.lifetime, units)}</dd>
            </div>
          ))}
      </dl>
      {onOpen && (
        <button type="button" className={secondaryClass} onClick={onOpen}>
          {t('workshop.review.openDetails')}
        </button>
      )}
    </div>
  )
}
