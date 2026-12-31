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
import { keptTime, resolveChangeTime } from '../changeTimeValue'
import { editTargetOf, serviceForEdit } from '../operationEdit'
import { careService, seriesRef } from './commands'
import { CareForm, fieldClass, inputClass, mutedClass } from '../controls'
import type { CareChange, CareRow, MaintenanceProps } from './types'
import type { CareEditorRecords } from './useCareEditorRecords'
import type { SeriesDefinition, ServicePoint, ServiceSeries, WearDirection } from '@/api/workshop'
import { newUuid } from '@/lib/uuid'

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

function initialSeriesId(list: readonly ServiceSeries[], preset?: SeriesDefinition) {
  if (preset) return list.find(item => item.key === preset.key)?.id ?? ''
  return list.length === 1 ? list[0].id : ''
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
  operation,
  drifts,
  measurementSeries: knownSeries,
  onClose,
  onReview,
}: MeasurementEditorProps) {
  const { t, i18n } = useTranslation()
  const schema = useGearSchema()
  const service = serviceForEdit(operation)
  const effectivePoint = service?.point ?? point
  const effectiveSeries = service?.series ?? series
  const target = operation ? editTargetOf(operation) : row.target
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
  const [chosen, setChosen] = useState(() => effectivePoint?.seriesId ?? seriesId ?? initialSeriesId(list, preset))
  const [newSeries, setNewSeries] = useState(kind === 'point' && !chosen && (!!preset || !list.length))
  const [presetKey, setPresetKey] = useState(newSeries ? (preset?.key ?? '') : '')
  const [customKey] = useState(() => newUuid())
  const initialSeries = effectiveSeries ?? (newSeries ? preset : undefined)
  const [name, setName] = useState(initialSeries?.name ?? '')
  const [unit, setUnit] = useState(initialSeries?.unit ?? '')
  const [direction, setDirection] = useState<WearDirection>(initialSeries?.direction ?? 'decreasing')
  const [limit, setLimit] = useState(initialSeries?.limit?.toString() ?? '')
  const [value, setValue] = useState(effectivePoint?.value?.toString() ?? '')
  const [time, setTime] = useState<ChangeTimeValue>({ mode: point ? 'original' : 'now' })
  const context = {
    zone,
    activities,
    original: point && recordedTime(point, operations, drifts),
    operations: operations?.filter(op => op.id !== point?.operationId),
  }
  const resolved = resolveChangeTime(time, context)
  const definesSeries = kind === 'series' || newSeries
  const selectedSeries = list.find(item => item.id === chosen) ?? (point && knownSeries?.[chosen])
  const recordedSeriesTime =
    series && operation && recordedTime({ at: operation.at, operationId: operation.id }, operations, drifts)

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
            key: effectiveSeries?.key ?? (presetKey || customKey),
            unit: unit.trim(),
            direction,
            limit: limit ? Number(limit) : undefined,
          }
          // The reading owns the activity boundary and same-time order.
          const definitionTime = recordedSeriesTime
            ? keptTime(recordedSeriesTime)
            : ({ ok: true, at: confirmed.at } as const)
          changes.push(
            careService(
              target,
              definitionTime,
              { series: definition },
              series ? { supersedes: series.operationId } : { ref: seriesRef },
            ),
          )
        }
        if (kind === 'point') {
          changes.push(
            careService(
              target,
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
      {recordedSeriesTime?.drifted && (
        <p className={mutedClass}>{t('workshop.history.correction.detachDriftedAnchor')}</p>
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
