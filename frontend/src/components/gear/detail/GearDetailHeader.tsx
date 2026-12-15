import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { getActiveSchema } from '@/lib/gearSchema'
import { gearTypeLabel as schemaGearTypeLabel } from '@/lib/gearSchemaHelpers'
import type { Gear, GearStatus } from '@/api/types'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { formatDateLong } from './formatDate'

interface GearDetailHeaderProps {
  gear: Gear
  onEdit: () => void
  onStatusChange: (status: GearStatus) => void
  statusPending: boolean
}

export default function GearDetailHeader({ gear, onEdit, onStatusChange, statusPending }: GearDetailHeaderProps) {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  return (
    <div className="flex items-start justify-between">
      <div>
        <h1 className="text-2xl font-semibold text-neutral-900 dark:text-neutral-100">{gear.name}</h1>
        <p className="text-sm text-neutral-500 dark:text-neutral-400 mt-1">
          {schemaGearTypeLabel(getActiveSchema(), gear.type, language)}
          {gear.sub_type && ` / ${subTypeLabel(gear.sub_type, t)}`}
          {gear.brand && ` - ${gear.brand}`}
          {gear.model && ` ${gear.model}`}
        </p>
        {gear.purchased_at && (
          <p className="text-xs text-neutral-400 mt-1">
            {t('gearPages.detail.purchased', { date: formatDateLong(gear.purchased_at, i18n.language) })}
          </p>
        )}
        <GearStatusBadge status={gear.status} />
      </div>
      <div className="flex gap-2">
        <button
          onClick={onEdit}
          className="px-3 py-1.5 rounded-lg text-sm font-medium text-neutral-700 dark:text-neutral-300 bg-neutral-100 dark:bg-neutral-800 hover:bg-neutral-200 dark:hover:bg-neutral-700 transition-colors cursor-pointer"
        >
          {t('gearPages.actions.edit')}
        </button>
        <StatusMenu current={gear.status} onSelect={onStatusChange} disabled={statusPending} />
      </div>
    </div>
  )
}

function GearStatusBadge({ status }: { status: GearStatus }) {
  const { t } = useTranslation()
  const styles: Record<GearStatus, string> = {
    active: 'bg-emerald-100 text-emerald-700 dark:bg-emerald-900/30 dark:text-emerald-400',
    stored: 'bg-amber-100 text-amber-700 dark:bg-amber-900/30 dark:text-amber-400',
    retired: 'bg-neutral-100 text-neutral-500 dark:bg-neutral-800 dark:text-neutral-400',
  }
  return (
    <span className={`inline-block mt-2 px-2 py-0.5 rounded text-xs font-medium ${styles[status]}`}>
      {t(`gearPages.status.${status}`)}
    </span>
  )
}

function StatusMenu({
  current,
  onSelect,
  disabled,
}: {
  current: GearStatus
  onSelect: (s: GearStatus) => void
  disabled: boolean
}) {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  const allOptions: { value: GearStatus; label: string; color: string }[] = [
    { value: 'active', label: t('gearPages.statusActions.activate'), color: 'text-emerald-600 dark:text-emerald-400' },
    { value: 'stored', label: t('gearPages.statusActions.store'), color: 'text-amber-600 dark:text-amber-400' },
    { value: 'retired', label: t('gearPages.statusActions.retire'), color: 'text-rose-600 dark:text-rose-400' },
  ]
  const options = allOptions.filter(o => o.value !== current)

  return (
    <div className="relative">
      <button
        onClick={() => setOpen(!open)}
        disabled={disabled}
        className="px-3 py-1.5 rounded-lg text-sm font-medium text-neutral-700 dark:text-neutral-300 bg-neutral-100 dark:bg-neutral-800 hover:bg-neutral-200 dark:hover:bg-neutral-700 transition-colors cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
      >
        {t('gearPages.statusActions.change')}
      </button>
      {open && (
        <>
          <div className="fixed inset-0 z-10" onClick={() => setOpen(false)} />
          <div className="absolute right-0 top-full mt-1 z-20 bg-white dark:bg-neutral-900 border border-neutral-200 dark:border-neutral-700 rounded-lg shadow-lg py-1 min-w-[140px]">
            {options.map(o => (
              <button
                key={o.value}
                onClick={() => {
                  onSelect(o.value)
                  setOpen(false)
                }}
                className={`w-full text-left px-3 py-1.5 text-sm hover:bg-neutral-50 dark:hover:bg-neutral-800 cursor-pointer ${o.color}`}
              >
                {o.label}
              </button>
            ))}
          </div>
        </>
      )}
    </div>
  )
}

function subTypeLabel(subType: string, t: ReturnType<typeof useTranslation>['t']): string {
  const labels: Record<string, string> = {
    mountain: t('gearPages.subtypes.mountain'),
    road: t('gearPages.subtypes.road'),
    gravel: t('gearPages.subtypes.gravel'),
    cyclocross: t('gearPages.subtypes.cyclocross'),
    enduro: t('gearPages.subtypes.enduro'),
    downhill: t('gearPages.subtypes.downhill'),
    cross_country: t('gearPages.subtypes.crossCountry'),
    trail: t('gearPages.subtypes.trail'),
    touring: t('gearPages.subtypes.touring'),
    bmx: t('gearPages.subtypes.bmx'),
    fixie: t('gearPages.subtypes.fixie'),
    urban: t('gearPages.subtypes.urban'),
    e_bike: t('gearPages.subtypes.eBike'),
    hybrid: t('gearPages.subtypes.hybrid'),
  }
  return labels[subType] ?? subType
}
