import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { amountLabel } from '@/lib/currency'
import { getActiveSchema } from '@/lib/gearSchema'
import { gearSchemaLabelCandidates, gearTypeScope } from '@/lib/gearSchemaHelpers'
import { weightLabel } from '@/lib/technicalUnits'
import WeightInput from '@/components/gear/inputs/WeightInput'
import { useUser } from '@/providers/UserProvider'
import { fetchComponentPresets, type UpdateComponentPayload } from '@/api/gear'
import type { GearComponent, ComponentTypePreset } from '@/api/types'

export type ComponentFormData = UpdateComponentPayload & { name: string; type: string }

function isUsefulComponentPreset(
  schema: ReturnType<typeof getActiveSchema>,
  gearType: string,
  presetName: string,
): boolean {
  const name = presetName.trim().toLocaleLowerCase()
  if (!name) return false

  const scope = gearTypeScope(schema, gearType)
  const componentLabels = new Set(
    (schema.componentTypes ?? []).flatMap(ct => gearSchemaLabelCandidates(ct).map(label => label.toLocaleLowerCase())),
  )
  const gearTypeLabelsInScope = new Set(
    schema.gearTypes
      .filter(gt => gearTypeScope(schema, gt.key) === scope)
      .flatMap(gt => gearSchemaLabelCandidates(gt).map(label => label.toLocaleLowerCase())),
  )

  return !gearTypeLabelsInScope.has(name) || componentLabels.has(name)
}

export default function ComponentForm({
  component,
  gearType,
  currency,
  onSave,
  onCancel,
  isSaving,
}: {
  component?: GearComponent
  gearType: string
  /** Currency the equipment records its prices in. */
  currency?: string
  onSave: (data: ComponentFormData) => void
  onCancel: () => void
  isSaving?: boolean
}) {
  const { t } = useTranslation()
  const { units } = useUser()
  const [usePreset, setUsePreset] = useState(!component)
  const [presetId, setPresetId] = useState('')
  const [name, setName] = useState(component?.name ?? '')
  const [type, setType] = useState(component?.type ?? '')
  const [brand, setBrand] = useState(component?.brand ?? '')
  const [model, setModel] = useState(component?.model ?? '')
  const [weightG, setWeightG] = useState(component?.weight_g ?? undefined)
  const [purchasePrice, setPurchasePrice] = useState(component?.purchase_price?.toString() ?? '')
  const [purchaseDate, setPurchaseDate] = useState(component?.purchase_date?.split('T')[0] ?? '')
  const [serialNumber, setSerialNumber] = useState(component?.serial_number ?? '')
  const schema = getActiveSchema()

  const { data: presets } = useQuery({
    queryKey: ['component-presets', gearType],
    queryFn: () => fetchComponentPresets(gearType),
    enabled: usePreset && !component,
  })

  function selectPreset(id: string) {
    setPresetId(id)
    const preset = presets?.find(p => p.id === id)
    if (preset) {
      setType(preset.name)
    }
  }

  function handleSubmit(e: React.FormEvent) {
    e.preventDefault()
    const trimmedType = type.trim()
    if (!trimmedType) return
    onSave({
      name: name.trim() || trimmedType,
      type: trimmedType,
      brand: brand.trim() || null,
      model: model.trim() || null,
      weight_g: weightG ?? null,
      purchase_price: purchasePrice ? parseFloat(purchasePrice) : null,
      purchase_date: purchaseDate || null,
      serial_number: serialNumber.trim() || null,
    })
  }

  const filteredPresets = (presets ?? []).filter(p => isUsefulComponentPreset(schema, gearType, p.name))
  const groupedPresets = filteredPresets.reduce(
    (acc, p) => {
      const cat = p.category
      if (!acc[cat]) acc[cat] = []
      acc[cat].push(p)
      return acc
    },
    {} as Record<string, ComponentTypePreset[]>,
  )

  const categoryLabels: Record<string, string> = {
    antrieb: t('gearPages.componentCategories.drivetrain'),
    drivetrain: t('gearPages.componentCategories.drivetrain'),
    bremsen: t('gearPages.componentCategories.brakes'),
    braking: t('gearPages.componentCategories.brakes'),
    reifen: t('gearPages.componentCategories.tires'),
    wheels: t('gearPages.componentCategories.wheels'),
    frame: t('gearPages.componentCategories.frame'),
    fahrwerk: t('gearPages.componentCategories.suspension'),
    suspension: t('gearPages.componentCategories.suspension'),
    ebike: t('gearPages.subtypes.eBike'),
    lighting: t('gearPages.componentCategories.lighting'),
    accessories: t('gearPages.componentCategories.accessories'),
    shoes: t('gearPages.componentCategories.shoes'),
    sole: t('gearPages.componentCategories.sole'),
    insole: t('gearPages.componentCategories.insole'),
    ski: t('gearPages.componentCategories.ski'),
    base: t('gearPages.componentCategories.base'),
    edge: t('gearPages.componentCategories.edge'),
    binding: t('gearPages.componentCategories.binding'),
  }

  return (
    <form onSubmit={handleSubmit} className="space-y-3">
      {!component && filteredPresets.length > 0 && (
        <div>
          <div className="flex items-center gap-2 mb-2">
            <label className="flex items-center gap-1.5 text-sm cursor-pointer">
              <input
                type="radio"
                checked={usePreset}
                onChange={() => setUsePreset(true)}
                className="text-accent-DEFAULT"
              />
              <span className="text-neutral-700 dark:text-neutral-300">{t('gearPages.components.preset')}</span>
            </label>
            <label className="flex items-center gap-1.5 text-sm cursor-pointer">
              <input
                type="radio"
                checked={!usePreset}
                onChange={() => setUsePreset(false)}
                className="text-accent-DEFAULT"
              />
              <span className="text-neutral-700 dark:text-neutral-300">{t('gearPages.components.customType')}</span>
            </label>
          </div>

          {usePreset && (
            <select
              value={presetId}
              onChange={e => selectPreset(e.target.value)}
              className="w-full rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-sm px-2.5 py-1.5 text-neutral-900 dark:text-neutral-100"
            >
              <option value="">{t('gearPages.components.choosePreset')}</option>
              {Object.entries(groupedPresets).map(([cat, items]) => (
                <optgroup key={cat} label={categoryLabels[cat] ?? cat}>
                  {items.map(p => (
                    <option key={p.id} value={p.id}>
                      {p.name}
                    </option>
                  ))}
                </optgroup>
              ))}
            </select>
          )}
        </div>
      )}

      <div className="grid grid-cols-2 gap-3">
        <input
          type="text"
          value={name}
          onChange={e => setName(e.target.value)}
          placeholder={t('gearPages.form.name')}
          className="border border-neutral-300 dark:border-neutral-700 rounded-lg px-3 py-2 bg-white dark:bg-neutral-900 text-neutral-900 dark:text-neutral-100 text-sm focus:ring-2 focus:ring-accent-DEFAULT focus:border-transparent"
        />
        <input
          type="text"
          value={type}
          onChange={e => setType(e.target.value)}
          required
          placeholder={t('gearPages.components.typeRequired')}
          className="border border-neutral-300 dark:border-neutral-700 rounded-lg px-3 py-2 bg-white dark:bg-neutral-900 text-neutral-900 dark:text-neutral-100 text-sm focus:ring-2 focus:ring-accent-DEFAULT focus:border-transparent"
        />
        <input
          type="text"
          value={brand}
          onChange={e => setBrand(e.target.value)}
          placeholder={t('gearPages.form.brand')}
          className="border border-neutral-300 dark:border-neutral-700 rounded-lg px-3 py-2 bg-white dark:bg-neutral-900 text-neutral-900 dark:text-neutral-100 text-sm focus:ring-2 focus:ring-accent-DEFAULT focus:border-transparent"
        />
        <input
          type="text"
          value={model}
          onChange={e => setModel(e.target.value)}
          placeholder={t('gearPages.form.model')}
          className="border border-neutral-300 dark:border-neutral-700 rounded-lg px-3 py-2 bg-white dark:bg-neutral-900 text-neutral-900 dark:text-neutral-100 text-sm focus:ring-2 focus:ring-accent-DEFAULT focus:border-transparent"
        />
        <WeightInput
          value={weightG}
          onChange={setWeightG}
          aria-label={weightLabel(units, t)}
          placeholder={weightLabel(units, t)}
          className="border border-neutral-300 dark:border-neutral-700 rounded-lg px-3 py-2 bg-white dark:bg-neutral-900 text-neutral-900 dark:text-neutral-100 text-sm focus:ring-2 focus:ring-accent-DEFAULT focus:border-transparent"
        />
        <input
          type="number"
          value={purchasePrice}
          onChange={e => setPurchasePrice(e.target.value)}
          placeholder={amountLabel(t('gearPages.form.purchasePrice'), currency)}
          step="0.01"
          className="border border-neutral-300 dark:border-neutral-700 rounded-lg px-3 py-2 bg-white dark:bg-neutral-900 text-neutral-900 dark:text-neutral-100 text-sm focus:ring-2 focus:ring-accent-DEFAULT focus:border-transparent"
        />
        <input
          type="date"
          value={purchaseDate}
          onChange={e => setPurchaseDate(e.target.value)}
          className="border border-neutral-300 dark:border-neutral-700 rounded-lg px-3 py-2 bg-white dark:bg-neutral-900 text-neutral-900 dark:text-neutral-100 text-sm focus:ring-2 focus:ring-accent-DEFAULT focus:border-transparent"
        />
        <input
          type="text"
          value={serialNumber}
          onChange={e => setSerialNumber(e.target.value)}
          placeholder={t('gearPages.components.serialNumber')}
          className="border border-neutral-300 dark:border-neutral-700 rounded-lg px-3 py-2 bg-white dark:bg-neutral-900 text-neutral-900 dark:text-neutral-100 text-sm focus:ring-2 focus:ring-accent-DEFAULT focus:border-transparent"
        />
      </div>
      <div className="flex gap-2 justify-end">
        <button
          type="button"
          onClick={onCancel}
          className="px-3 py-1.5 rounded-lg text-sm text-neutral-600 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors cursor-pointer"
        >
          {t('gearPages.actions.cancel')}
        </button>
        <button
          type="submit"
          disabled={isSaving || !name.trim() || !type.trim()}
          className="px-3 py-1.5 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed transition-colors cursor-pointer"
        >
          {isSaving ? t('gearPages.actions.saving') : t('gearPages.actions.save')}
        </button>
      </div>
    </form>
  )
}
