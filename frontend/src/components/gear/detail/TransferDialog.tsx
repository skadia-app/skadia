import { useState } from 'react'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { getActiveSchema } from '@/lib/gearSchema'
import { gearTypeAppliesToTarget, gearTypeLabel as schemaGearTypeLabel, gearTypeScope } from '@/lib/gearSchemaHelpers'
import { transferComponent, fetchGear } from '@/api/gear'
import type { Gear, GearComponent } from '@/api/types'
import { supportedLanguageFrom } from '@/i18n/localizedString'

export default function TransferDialog({
  component,
  currentGearId,
  currentGearType,
  onClose,
}: {
  component: GearComponent
  currentGearId: string
  currentGearType: string
  onClose: () => void
}) {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const queryClient = useQueryClient()
  const [targetId, setTargetId] = useState('')

  const { data: allGear } = useQuery({
    queryKey: ['gear-for-transfer'],
    queryFn: () => fetchGear('active'),
  })

  const mutation = useMutation({
    mutationFn: () => transferComponent(component.id, targetId),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['gear-detail'] })
      queryClient.invalidateQueries({ queryKey: ['gear'] })
      onClose()
    },
  })

  const schema = getActiveSchema()
  const targets =
    allGear?.filter(g => g.id !== currentGearId && isTransferTargetCompatible(component, currentGearType, g, schema)) ??
    []

  return (
    <div className="mt-3 p-3 bg-blue-50 dark:bg-blue-900/20 rounded-lg">
      <div className="text-sm font-medium text-blue-900 dark:text-blue-300 mb-2">
        {t('gearPages.components.transferComponent')}
      </div>
      <div className="flex items-center gap-2">
        <select
          value={targetId}
          onChange={e => setTargetId(e.target.value)}
          className="flex-1 rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-sm px-2.5 py-1.5 text-neutral-900 dark:text-neutral-100"
        >
          <option value="">{t('gearPages.components.chooseTarget')}</option>
          {targets.map(g => (
            <option key={g.id} value={g.id}>
              {g.name} ({schemaGearTypeLabel(schema, g.type, language)})
            </option>
          ))}
        </select>
        <button
          onClick={() => mutation.mutate()}
          disabled={!targetId || mutation.isPending}
          className="px-3 py-1.5 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed transition-colors cursor-pointer"
        >
          {mutation.isPending ? '...' : t('gearPages.components.transfer')}
        </button>
        <button
          onClick={onClose}
          className="px-3 py-1.5 rounded-lg text-sm text-neutral-600 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800 cursor-pointer"
        >
          {t('gearPages.actions.cancel')}
        </button>
      </div>
      {mutation.isError && <p className="text-xs text-rose-500 mt-1">{t('gearPages.components.transferFailed')}</p>}
      {allGear && targets.length === 0 && (
        <p className="text-xs text-neutral-500 dark:text-neutral-400 mt-2">
          {t('gearPages.components.noCompatibleTarget')}
        </p>
      )}
    </div>
  )
}

function isTransferTargetCompatible(
  component: GearComponent,
  currentGearType: string,
  target: Gear,
  schema: ReturnType<typeof getActiveSchema>,
): boolean {
  const sourceScope = gearTypeScope(schema, currentGearType)
  const targetScope = gearTypeScope(schema, target.type, target.scope)
  if (sourceScope !== targetScope) return false

  const presetType = component.preset_gear_type_key
  if (presetType) {
    if (presetType === 'bike' && target.type === 'e_bike') return true
    return gearTypeAppliesToTarget(schema, presetType, target.type)
  }

  const componentScope = component.type.includes('.') ? component.type.split('.')[0] : ''
  if (componentScope && componentScope !== targetScope) return false

  return true
}
