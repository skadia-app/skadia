import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { useCareSummary } from '../careSummary'
import { title } from '../catalog/model'
import { secondaryClass } from '../controls'
import { equipmentStart } from '../equipment/typeStart'
import { PartDetail } from '../PartDetail'
import { PartMeasurements } from '../PartMeasurements'
import { Parts } from '../Parts'
import { usable } from '../rows'
import { workshopImage } from '../WorkshopThumbnail'
import { EquipmentUse } from './EquipmentUse'
import type { EquipmentDetailProps } from './types'
import { UnprovenParts } from './UnprovenParts'

export interface EquipmentComponentsProps extends EquipmentDetailProps {
  partsPending?: boolean
  retryParts?: () => void
  equipmentNames: ReadonlyMap<string, string>
  onBesideChange?: (open: boolean) => void
}

/** Parts of one piece of equipment, with the selected part's detail beside or instead of the list. */
export function EquipmentComponents({
  gear,
  head,
  rows,
  partsPending,
  retryParts,
  selection,
  links,
  editors,
  equipmentNames,
  onBesideChange,
}: EquipmentComponentsProps) {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const schema = useGearSchema()
  const [partsOf, setPartsOf] = useState<string>()
  const care = useCareSummary(head.zone)
  const query = { view: 'equipment' as const, gear: gear.id }
  // Shoes or a rope are used as a whole: an empty list of parts says nothing about them.
  const layout = head.gear && equipmentStart(schema, head.gear.typeKey)
  const whole =
    head.gear &&
    !layout?.templates.length &&
    !layout?.partsList &&
    head.counts.items === 0 &&
    !links.partId &&
    links.search.get('unplaced') !== '1' &&
    partsOf !== gear.id
      ? head.gear
      : undefined
  return (
    <div className="space-y-3">
      {!selection.historical && (
        <UnprovenParts
          gearId={gear.id}
          gearName={gear.name}
          zone={head.zone}
          onReview={editors.start}
          onMounting={row => editors.openMounting(row, gear.id)}
          onStart={editors.openStart}
        />
      )}
      {whole ? (
        <EquipmentUse
          row={whole}
          zone={head.zone}
          readOnly={selection.historical}
          links={links}
          editors={editors}
          onParts={() => setPartsOf(gear.id)}
        />
      ) : (
        <Parts
          query={query}
          // The page's head carries one row only; show the complete parts until the list has its own page.
          view={{ ...head, items: [...rows] }}
          selection={selection}
          selectedPartId={links.partId}
          onSelect={id => links.edit({ component: id })}
          onChange={editors.open}
          maintenanceFor={care.forList(rows, head.rotations ?? [], notice =>
            links.openNotice({ ...notice, gearId: notice.gearId ?? gear.id }),
          )}
          equipmentNames={equipmentNames}
          unplaced={links.search.get('unplaced') === '1'}
          onUnplacedChange={value => links.edit({ unplaced: value ? '1' : null }, true)}
          onBesideChange={onBesideChange}
          firstParts={
            head.gear &&
            usable(head.gear) &&
            !selection.historical && (
              <div className="flex flex-wrap gap-2">
                {layout?.templates.map(template => (
                  <button
                    key={template.key}
                    type="button"
                    className={secondaryClass}
                    onClick={() => editors.openTemplate(template)}
                  >
                    {t('workshop.equipment.start.template', { name: title(template, language) })}
                  </button>
                ))}
                <button type="button" className={secondaryClass} onClick={() => editors.open('attach', head.gear)}>
                  {t('workshop.parts.attach.fromStock')}
                </button>
              </div>
            )
          }
          renderImage={row => workshopImage(row)}
          renderDetail={(partId, close, beside, select, maintenance) => (
            <PartDetail
              partId={partId}
              query={query}
              selection={selection}
              onClose={close}
              beside={beside}
              onChange={editors.open}
              maintenance={maintenance}
              equipmentNames={equipmentNames}
              onCare={editors.openCare}
              onSelectPart={select}
              parts={partsPending ? undefined : rows}
              retryParts={retryParts}
              renderMeasurements={(row, past) => (
                <PartMeasurements row={row} zone={head.zone} onEdit={past ? undefined : editors.openCare} />
              )}
            />
          )}
        />
      )}
    </div>
  )
}
