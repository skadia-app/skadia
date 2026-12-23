import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import type { MapLayerRole, MapLayerSourceKind } from '@/api/mapLayers'
import VectorOverlayHint from '@/components/VectorOverlayHint'
import { addressMissing, type MapLayerForm } from '@/lib/mapLayerForm'

// The plain fields of a map layer form, for maps of the installation and for own maps.

const LABEL = 'block text-sm font-medium text-neutral-700 dark:text-neutral-300'
const INPUT =
  'w-full rounded-md border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100 px-3 py-1.5 text-sm focus:outline-none focus:ring-1 focus:ring-accent-DEFAULT disabled:opacity-50'

interface FieldProps<Field extends keyof MapLayerForm> {
  id: string
  form: Pick<MapLayerForm, Field>
  onChange: (update: Pick<MapLayerForm, Field>) => void
}

interface ChoiceProps<Value> {
  label: string
  /** The values on offer, in this order. */
  options: readonly { value: Value; label: string }[]
  /** Id of the text that says why the choice cannot be changed. */
  fixedHint?: string
  /** Explains the choice below it. */
  children?: ReactNode
}

export function MapNameField({ id, form, onChange }: FieldProps<'name'>) {
  const { t } = useTranslation()
  return (
    <div className="space-y-1">
      <label htmlFor={id} className={LABEL}>
        {t('mapLayers.fields.name')}
      </label>
      <input
        id={id}
        type="text"
        value={form.name}
        onChange={e => onChange({ name: e.target.value })}
        className={INPUT}
      />
    </div>
  )
}

export function MapRoleField({
  id,
  form,
  label,
  options,
  fixedHint,
  children,
  onChange,
}: FieldProps<'role'> & ChoiceProps<MapLayerRole>) {
  return (
    <fieldset className="space-y-1 disabled:opacity-50" disabled={fixedHint !== undefined} aria-describedby={fixedHint}>
      <legend className="text-sm font-medium text-neutral-700 dark:text-neutral-300">{label}</legend>
      <div className="flex gap-4">
        {options.map(option => (
          <label key={option.value} className="flex items-center gap-2 cursor-pointer">
            <input
              type="radio"
              name={id}
              value={option.value}
              checked={form.role === option.value}
              onChange={() => onChange({ role: option.value })}
              className="accent-accent-DEFAULT"
            />
            <span className="text-sm text-neutral-700 dark:text-neutral-300">{option.label}</span>
          </label>
        ))}
      </div>
      {children}
    </fieldset>
  )
}

/** The kind of source. What a change means for the addresses is up to the form. */
export function MapSourceKindField<SourceKind extends MapLayerSourceKind>({
  id,
  value,
  label,
  options,
  fixedHint,
  children,
  onChange,
}: ChoiceProps<SourceKind> & { id: string; value: SourceKind; onChange: (kind: SourceKind) => void }) {
  return (
    <div className="space-y-1">
      <label htmlFor={id} className={LABEL}>
        {label}
      </label>
      <select
        id={id}
        disabled={fixedHint !== undefined}
        aria-describedby={fixedHint}
        value={value}
        onChange={e => onChange(e.target.value as SourceKind)}
        className={INPUT}
      >
        {options.map(option => (
          <option key={option.value} value={option.value}>
            {option.label}
          </option>
        ))}
      </select>
      {children}
    </div>
  )
}

export function MapStyleAddressField({
  id,
  label,
  form,
  fixedHint,
  onChange,
}: {
  id: string
  label: string
  form: MapLayerForm
  /** Id of the text that says why the address cannot be changed. */
  fixedHint?: string
  onChange: (update: Pick<MapLayerForm, 'style_url'>) => void
}) {
  const { t } = useTranslation()
  const missing = addressMissing(form)
  return (
    <div className="space-y-1">
      <label htmlFor={id} className={LABEL}>
        {label}
      </label>
      <input
        id={id}
        disabled={fixedHint !== undefined}
        aria-describedby={fixedHint ?? `${id}-empty ${id}-overlay-hint`}
        type="url"
        required
        aria-invalid={missing}
        value={form.style_url}
        onChange={e => onChange({ style_url: e.target.value })}
        placeholder="https://example.com/style.json"
        className={INPUT}
      />
      <VectorOverlayHint id={`${id}-overlay-hint`} form={form} />
      <p id={`${id}-empty`} role="status" className="text-xs text-red-500 dark:text-red-400">
        {missing && t('components.userCustomLayers.validation.urlRequired')}
      </p>
    </div>
  )
}

export function MapAttributionField({ id, form, onChange }: FieldProps<'attribution'>) {
  const { t } = useTranslation()
  return (
    <div className="space-y-1">
      <label htmlFor={id} className={LABEL}>
        {t('mapLayers.fields.attribution')}
      </label>
      <textarea
        id={id}
        value={form.attribution}
        onChange={e => onChange({ attribution: e.target.value })}
        rows={2}
        className={`${INPUT} resize-none`}
      />
    </div>
  )
}

export function MapOpacityField({ id, form, onChange }: FieldProps<'default_opacity_pct'>) {
  const { t } = useTranslation()
  return (
    <div className="space-y-1">
      <label
        htmlFor={id}
        className="flex items-center justify-between text-sm font-medium text-neutral-700 dark:text-neutral-300"
      >
        <span>{t('mapLayers.fields.defaultOpacity')}</span>
        <span className="tabular-nums text-neutral-500">{form.default_opacity_pct}%</span>
      </label>
      <input
        id={id}
        type="range"
        min={0}
        max={100}
        value={form.default_opacity_pct}
        onChange={e => onChange({ default_opacity_pct: e.target.value })}
        className="w-full accent-accent-DEFAULT"
      />
    </div>
  )
}

/** Whether a base map writes its own summit names. Not evaluated for the offline map. */
export function MapPeakNamesField({
  id,
  form,
  onChange,
}: {
  id: string
  form: Pick<MapLayerForm, 'role' | 'source_kind' | 'labels_peaks'>
  onChange: (update: Pick<MapLayerForm, 'labels_peaks'>) => void
}) {
  const { t } = useTranslation()
  if (form.role !== 'base' || form.source_kind === 'protomaps_offline') return null
  return (
    <div className="space-y-1">
      <label className="flex items-center gap-2 cursor-pointer">
        <input
          type="checkbox"
          checked={form.labels_peaks}
          onChange={e => onChange({ labels_peaks: e.target.checked })}
          aria-describedby={`${id}-hint`}
          className="h-4 w-4 rounded border-neutral-300 accent-accent-DEFAULT"
        />
        <span className="text-sm text-neutral-700 dark:text-neutral-300">{t('mapLayers.labelsPeaks.label')}</span>
      </label>
      <p id={`${id}-hint`} className="text-xs text-neutral-400 dark:text-neutral-500">
        {t('mapLayers.labelsPeaks.hint')}
      </p>
    </div>
  )
}
