import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { unitLabel } from '@/lib/technicalUnits'
import { defaultsFor } from '../editor/catalog'
import { measurementSeries } from './measurementPresets'
import { NumberField } from '../NumberField'
import { ChangeTime, type ChangeTimeValue } from '../ChangeTime'
import { recordedTime } from '../activityAnchors'
import { resolveChangeTime } from '../changeTimeValue'
import { careService, seriesRef } from './commands'
import { CareForm, fieldClass, inputClass, mutedClass } from '../controls'
import type { CareChange, CareRow, MaintenanceProps } from './types'
import type { CareEditorRecords } from './useCareEditorRecords'
import type { SeriesDefinition, ServicePoint, ServiceSeries, WearDirection } from '@/api/workshop'

interface MeasurementEditorProps extends Pick<MaintenanceProps, 'zone'>, CareEditorRecords {
  row: CareRow
  kind: 'series' | 'point'
  series?: ServiceSeries
  point?: ServicePoint
  seriesId?: string
  preset?: SeriesDefinition
  onReview: (changes: CareChange[]) => void
  onClose: () => void
}

export function MeasurementEditor({
  row,
  kind,
  series,
  point,
  seriesId,
  preset,
  zone,
  activities,
  operations,
  drifts,
  onClose,
  onReview,
}: MeasurementEditorProps) {
  const { t, i18n } = useTranslation()
  const schema = useGearSchema()
  // What the catalog measures on parts of this type.
  const suggested = (
    row.target.kind === 'part' && row.typeKey
      ? (defaultsFor(schema, { ...row, typeKey: row.typeKey }).measurements ?? [])
      : []
  ).map(item => measurementSeries(item, supportedLanguageFrom(i18n.language)))
  const list = row.care?.series ?? []
  const presets = [...(preset ? [preset] : []), ...suggested.filter(item => item.key !== preset?.key)].filter(
    item => !list.some(existing => existing.key === item.key),
  )
  const [chosen, setChosen] = useState(
    point?.seriesId ??
      seriesId ??
      (preset ? list.find(item => item.key === preset.key)?.id : list.length === 1 ? list[0].id : undefined) ??
      '',
  )
  const [newSeries, setNewSeries] = useState(kind === 'point' && !chosen && (!!preset || !list.length))
  const [presetKey, setPresetKey] = useState(newSeries ? (preset?.key ?? '') : '')
  const [customKey] = useState(() => crypto.randomUUID())
  const [name, setName] = useState(series?.name ?? (newSeries ? preset?.name : undefined) ?? '')
  const [unit, setUnit] = useState(series?.unit ?? (newSeries ? preset?.unit : undefined) ?? '')
  const [direction, setDirection] = useState<WearDirection>(
    series?.direction ?? (newSeries ? preset?.direction : undefined) ?? 'decreasing',
  )
  const [limit, setLimit] = useState((series?.limit ?? (newSeries ? preset?.limit : undefined))?.toString() ?? '')
  const [value, setValue] = useState(point?.value?.toString() ?? '')
  const [time, setTime] = useState<ChangeTimeValue>({ mode: point ? 'original' : 'now' })
  const context = {
    zone,
    activities,
    original: point && recordedTime(point, operations, drifts),
    operations: operations?.filter(op => op.id !== point?.operationId),
  }
  const resolved = resolveChangeTime(time, context)
  const definesSeries = kind === 'series' || newSeries
  const selectedSeries = list.find(item => item.id === chosen)

  function problem() {
    if (!definesSeries && !selectedSeries) return t('workshop.care.problems.series')
    if (definesSeries) {
      if (!name.trim()) return t('workshop.care.problems.quantity')
      if (!unit.trim()) return t('workshop.care.problems.unit')
      if (limit && !Number.isFinite(Number(limit))) return t('workshop.care.problems.measurementLimit')
    }
    if (kind === 'series') return undefined
    if (!value.trim() || !Number.isFinite(Number(value))) return t('workshop.care.problems.reading')
    if (!resolved.ok) return t('workshop.editor.errors.time')
  }

  return (
    <CareForm
      onClose={onClose}
      problem={problem()}
      onSubmit={event => {
        event.preventDefault()
        if (problem()) return
        const confirmed = resolveChangeTime(time, context)
        if (!confirmed.ok) return
        const changes: CareChange[] = []
        if (definesSeries) {
          const definition: SeriesDefinition = {
            name: name.trim(),
            key: series?.key ?? (presetKey || customKey),
            unit: unit.trim(),
            direction,
            limit: limit ? Number(limit) : undefined,
          }
          // The reading owns the activity boundary and same-time order.
          const definitionTime = { ok: true, at: confirmed.at } as const
          changes.push(
            careService(
              row.target,
              definitionTime,
              { series: definition },
              series ? { supersedes: series.operationId } : { ref: seriesRef },
            ),
          )
        }
        if (kind === 'point') {
          changes.push(
            careService(
              row.target,
              confirmed,
              {
                point: { seriesId: newSeries ? seriesRef : chosen, value: Number(value) },
              },
              { supersedes: point?.operationId },
            ),
          )
        }
        onReview(changes)
      }}
    >
      {kind === 'point' && !point && (
        <label className={fieldClass}>
          {t('workshop.care.fields.series')}
          <select
            className={inputClass}
            value={newSeries ? ':new' : chosen}
            onChange={event => {
              setNewSeries(event.target.value === ':new')
              setChosen(event.target.value === ':new' ? '' : event.target.value)
            }}
          >
            <option value="">{t('workshop.care.fields.chooseSeries')}</option>
            {list.map(item => (
              <option key={item.id} value={item.id}>
                {item.name}
              </option>
            ))}
            <option value=":new">{t('workshop.care.actions.addSeries')}</option>
          </select>
        </label>
      )}
      {definesSeries && (
        <>
          {!series && presets.length > 0 && (
            <label className={fieldClass}>
              {t('workshop.care.fields.seriesPreset')}
              <select
                className={inputClass}
                value={presetKey}
                onChange={event => {
                  const preset = presets.find(item => item.key === event.target.value)
                  setPresetKey(preset?.key ?? '')
                  if (preset) {
                    setName(preset.name)
                    setUnit(preset.unit)
                    setDirection(preset.direction)
                    setLimit(preset.limit?.toString() ?? '')
                  }
                }}
              >
                <option value="">{t('workshop.care.fields.custom')}</option>
                {presets.map(preset => (
                  <option key={preset.key} value={preset.key}>
                    {preset.name}
                  </option>
                ))}
              </select>
            </label>
          )}
          <div className="grid gap-3 sm:grid-cols-2">
            <label className={fieldClass}>
              {t('workshop.care.fields.quantity')}
              <input className={inputClass} required value={name} onChange={event => setName(event.target.value)} />
            </label>
            <label className={fieldClass}>
              {t('workshop.care.fields.unit')}
              <input
                className={inputClass}
                required
                readOnly={!!series || !!presetKey}
                value={series || presetKey ? unitLabel(unit, t) : unit}
                onChange={event => setUnit(event.target.value)}
              />
            </label>
          </div>
          <div className="grid gap-3 sm:grid-cols-2">
            <label className={fieldClass}>
              {t('workshop.care.fields.direction')}
              <select
                className={inputClass}
                value={direction}
                onChange={event => setDirection(event.target.value as WearDirection)}
              >
                <option value="decreasing">{t('workshop.care.fields.decreasing')}</option>
                <option value="increasing">{t('workshop.care.fields.increasing')}</option>
              </select>
            </label>
            <label className={fieldClass}>
              {t('workshop.care.fields.measurementLimit')}
              <NumberField className={inputClass} signed value={limit} onChange={setLimit} />
            </label>
          </div>
        </>
      )}
      {kind === 'point' && (newSeries || !!selectedSeries) && (
        <>
          <label className={fieldClass}>
            {selectedSeries?.unit || unit
              ? t('workshop.care.fields.readingUnit', { unit: unitLabel(selectedSeries?.unit || unit, t) })
              : t('workshop.care.fields.reading')}
            <NumberField className={inputClass} signed required value={value} onChange={setValue} />
          </label>
          {!definesSeries && selectedSeries && selectedSeries.limit === undefined && (
            <p className={mutedClass}>{t('workshop.care.fields.missingLimit')}</p>
          )}
          <ChangeTime value={time} onChange={setTime} allowDateOnly {...context} />
        </>
      )}
    </CareForm>
  )
}
