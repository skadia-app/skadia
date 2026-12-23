import { useEffect, useRef, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import GearGeometryTab from '@/components/gear/GearGeometryTab'
import GearSportsTab from '@/components/gear/GearSportsTab'
import GearDocumentSection from '@/components/GearDocumentSection'
import { gearCard, gearCardHeader, gearCardTitle } from '@/components/gear/detail/gearCard'
import { GearImagesSection } from '@/components/gear/detail/GearImages'
import { formatDateLong } from '@/components/gear/detail/formatDate'
import { getActiveSchema } from '@/lib/gearSchema'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { gearSchemaLabel, gearTypeAttributes, optionSetOptions } from '@/lib/gearSchemaHelpers'
import { balanceMetrics } from '@/lib/gearUsageMetrics'
import { weightText } from '@/lib/technicalUnits'
import { useUser } from '@/providers/UserProvider'
import { linkClass, secondaryClass } from '../controls'
import type { EquipmentDetailProps } from './types'
import type { WorkshopRow } from '@/api/workshop'
import { LinkList } from '../IdentityExtras'
import { identityCodeKeys, identityCodeLabels, identityCodeText } from '../identityCodes'
import { fieldValueText } from '../partFields'
import { RecordedOpenings } from '../equipment/EquipmentOpeningFields'
import { technicalFields, withRecorded } from '../editor/catalog'

export type OverviewSection = 'sports' | 'opening' | 'geometry'

export interface EquipmentOverviewProps extends Pick<EquipmentDetailProps, 'gear' | 'links' | 'editors'> {
  /** The workshop row of the equipment, for its links and codes as the journal records them. */
  row?: WorkshopRow
  /** The time zone of the workshop. */
  zone?: string
}

function hasGearGeometry(type: string) {
  return gearTypeAttributes(getActiveSchema(), type).some(
    attribute => attribute.valueType === 'geometry' && !!attribute.subfields?.length,
  )
}

/** The master data of one piece of equipment once its history is kept in the workshop. */
export function EquipmentOverview({ gear, links, editors, row, zone }: EquipmentOverviewProps) {
  const { t, i18n } = useTranslation()
  const { units } = useUser()
  const schema = getActiveSchema()
  const geometry = hasGearGeometry(gear.type)
  const language = supportedLanguageFrom(i18n.language)
  const attributes = row?.identity?.attributes ?? row?.attributes ?? gear.attributes ?? {}
  // The geometry has its own section and the codes their own facts.
  const setup = { typeKey: gear.type, templateKey: row?.identity?.templateKey, attributes }
  const recorded = withRecorded(schema, row, setup)
  const technical = technicalFields(recorded, setup, 'gear').filter(field => field.valueType !== 'geometry')
  const openings = balanceMetrics.filter(metric => row?.lifetime?.[metric]?.opening)
  const requested = links.search.get('section')
  const sections = useRef<Partial<Record<OverviewSection, HTMLElement | null>>>({})

  useEffect(() => {
    const node = sections.current[requested as OverviewSection]
    if (!node) return
    node.scrollIntoView?.({ block: 'start' })
    node.focus({ preventScroll: true })
  }, [requested])

  function section(name: OverviewSection, title: string, body: ReactNode) {
    return (
      <section
        id={`overview-${name}`}
        ref={node => {
          sections.current[name] = node
        }}
        tabIndex={-1}
        aria-labelledby={`overview-${name}-title`}
        className={`${gearCard} scroll-mt-48 focus-visible:outline-2 focus-visible:outline-accent-DEFAULT`}
      >
        <div className={gearCardHeader}>
          <h2 id={`overview-${name}-title`} className={gearCardTitle}>
            {title}
          </h2>
          <button type="button" className={secondaryClass} onClick={() => editors.openEquipment(name)}>
            {t('gearPages.actions.edit')}
          </button>
        </div>
        {/* Changes go through the workshop editor so they can be previewed and dated. */}
        <fieldset disabled className="min-w-0 p-4">
          {body}
        </fieldset>
      </section>
    )
  }

  return (
    <div className="space-y-6">
      <p className="text-sm">
        <button type="button" className={linkClass} onClick={() => links.switchTab('history')}>
          {t('workshop.detail.overview.recentChanges')}
        </button>
      </p>

      {/* Photos and documents stand beside the facts on wide screens and between facts and sports on narrow ones. */}
      <div className="grid gap-6 xl:grid-cols-[minmax(0,1fr)_minmax(20rem,26rem)] xl:grid-rows-[auto_1fr] xl:items-start">
        <div className="min-w-0 space-y-6">
          <section className={gearCard} aria-labelledby="overview-facts">
            <div className={gearCardHeader}>
              <h2 id="overview-facts" className={gearCardTitle}>
                {t('workshop.detail.overview.facts')}
              </h2>
            </div>
            <dl className="grid gap-3 p-4 text-sm sm:grid-cols-2 lg:grid-cols-4">
              <Fact label={t('workshop.detail.overview.status')} value={t(`gearPages.status.${gear.status}`)} />
              <Fact
                label={t('gearPages.form.purchaseDate')}
                value={gear.purchased_at ? formatDateLong(gear.purchased_at, i18n.language) : undefined}
              />
              <Fact label={t('gearPages.form.brand')} value={gear.brand} />
              <Fact label={t('gearPages.form.model')} value={gear.model} />
              {identityCodeKeys.map(key => {
                const value = identityCodeText(attributes, key)
                return value ? <Fact key={key} label={t(identityCodeLabels[key])} value={value} /> : null
              })}
              {technical.map(field => {
                const options = (key: string) => optionSetOptions(recorded, key)
                const value = fieldValueText(attributes[field.key], field, options, t, language)
                return value ? <Fact key={field.key} label={gearSchemaLabel(field, language)} value={value} /> : null
              })}
              {gear.weight_g != null && (
                <Fact label={t('gearPages.form.weight')} value={weightText(gear.weight_g, units, i18n.language)} />
              )}
            </dl>
            {gear.notes && (
              <div className="border-t border-neutral-200 px-4 py-3 text-sm dark:border-neutral-800">
                <h3 className="text-xs text-neutral-600 dark:text-neutral-400">{t('gearPages.form.notes')}</h3>
                <p className="max-w-prose wrap-anywhere whitespace-pre-wrap">{gear.notes}</p>
              </div>
            )}
            {(row?.identity?.links ?? row?.links)?.length ? (
              <div className="border-t border-neutral-200 px-4 py-3 dark:border-neutral-800">
                <LinkList links={row?.identity?.links ?? row?.links} />
              </div>
            ) : null}
          </section>
        </div>
        <div className="min-w-0 space-y-6 xl:col-start-2 xl:row-span-2 xl:row-start-1">
          <GearImagesSection gearId={gear.id} />
          <GearDocumentSection gearId={gear.id} onShowCosts={() => links.switchTab('costs')} />
        </div>
        <div className="min-w-0 space-y-6">
          {section('sports', t('gearPages.detail.tabs.sports'), <GearSportsTab item={gear} />)}
          {section(
            'opening',
            t('workshop.equipment.opening.title'),
            openings.length ? (
              <RecordedOpenings row={row} metrics={openings} zone={zone} />
            ) : (
              <p className="text-sm text-neutral-600 dark:text-neutral-400">{t('workshop.equipment.opening.none')}</p>
            ),
          )}
          {geometry &&
            section(
              'geometry',
              t('gearPages.detail.tabs.geometry'),
              <GearGeometryTab item={gear} schema={schema} onChange={() => {}} />,
            )}
        </div>
      </div>
    </div>
  )
}

function Fact({ label, value }: { label: string; value?: string | null }) {
  return (
    <div className="min-w-0">
      <dt className="text-xs text-neutral-600 dark:text-neutral-400">{label}</dt>
      <dd className="wrap-anywhere font-medium">{value || '—'}</dd>
    </div>
  )
}
