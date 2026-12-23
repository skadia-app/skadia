import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopTarget } from '@/api/workshop'
import { fieldClass, inputClass, PrimaryAction } from '../workshop/controls'

export interface MergeItem {
  target: WorkshopTarget
  typeKey: string
  name: string
  /** Where a part is, to tell parts of one name apart. */
  place?: string
}

/** A deliberate choice of two entries of one type; parts are compared only this way. */
export function PairPicker({
  items,
  onCompare,
}: {
  items: readonly MergeItem[]
  onCompare: (source: WorkshopTarget, primary: WorkshopTarget) => void
}) {
  const { t } = useTranslation()
  const kinds = (['gear', 'part'] as const).filter(kind => items.some(item => item.target.kind === kind))
  const [chosenKind, setKind] = useState<'gear' | 'part'>('gear')
  const [sourceId, setSource] = useState('')
  const [primaryId, setPrimary] = useState('')
  const kind = kinds.includes(chosenKind) ? chosenKind : kinds[0]
  const options = items.filter(item => item.target.kind === kind)
  const source = options.find(item => item.target.id === sourceId)
  const partners = options.filter(item => item !== source && item.typeKey === source?.typeKey)
  const primary = partners.find(item => item.target.id === primaryId)

  const option = (item: MergeItem) => (
    <option key={item.target.id} value={item.target.id}>
      {[item.name, item.place].filter(Boolean).join(' · ')}
    </option>
  )
  return (
    <form
      className="space-y-3"
      onSubmit={event => {
        event.preventDefault()
        if (source && primary) onCompare(source.target, primary.target)
      }}
    >
      {kinds.length > 1 && (
        <fieldset className="flex flex-wrap gap-x-4 gap-y-1 text-sm">
          <legend className="sr-only">{t('gearPages.merge.kind')}</legend>
          {kinds.map(value => (
            <label key={value} className="flex min-h-8 cursor-pointer items-center gap-2">
              <input
                type="radio"
                name="merge-kind"
                className="accent-accent-DEFAULT"
                checked={kind === value}
                onChange={() => setKind(value)}
              />
              {t(`gearPages.merge.kinds.${value}`)}
            </label>
          ))}
        </fieldset>
      )}
      <div className="grid gap-3 sm:grid-cols-2">
        <label className={fieldClass}>
          {t('gearPages.merge.source')}
          <select className={inputClass} value={source ? sourceId : ''} onChange={e => setSource(e.target.value)}>
            <option value="">{t('gearPages.merge.choose')}</option>
            {options.map(option)}
          </select>
        </label>
        <label className={fieldClass}>
          {t('gearPages.merge.primary')}
          <select
            className={inputClass}
            value={primary ? primaryId : ''}
            disabled={!partners.length}
            onChange={e => setPrimary(e.target.value)}
          >
            <option value="">{t('gearPages.merge.choose')}</option>
            {partners.map(option)}
          </select>
        </label>
      </div>
      <div className="flex flex-wrap items-center justify-end gap-2">
        <PrimaryAction
          problem={
            source && primary
              ? undefined
              : t(source && !partners.length ? 'gearPages.merge.noPartner' : 'gearPages.merge.chooseBoth')
          }
          label={t('gearPages.merge.compare')}
        />
      </div>
    </form>
  )
}
