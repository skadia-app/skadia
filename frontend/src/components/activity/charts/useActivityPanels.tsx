import { useMemo } from 'react'
import { useTranslation } from 'react-i18next'
import { getSegmentGroup } from '@/lib/sportTaxonomy'
import { fieldLabel, fieldUnit, defaultSpeedMode, type FieldKey } from '@/lib/sportFieldLabels'
import {
  distanceToDisplayValue,
  elevationInputUnit,
  elevationToDisplayValue,
  temperatureDisplayUnit,
  temperatureToDisplayValue,
} from '@/lib/units'
import { type StreamPoint, type ActivityEvent } from '@/api/types'
import { CHART_TAB } from '@/components/activity/ChartTabs'
import { convertFiniteValues, hasValidData } from './chartData'
import { type XMode, type SplitMarker, computeSunMarkLines, computeGearData } from './timeline'
import { type ZoomRange } from './useChartZoom'
import { type TimelinePanelProps } from './chartInteractions'
import { currentLanguage } from './chartOptions'
import { ChartPanel, type LineOptions } from './ChartPanel'
import { SpeedPaceChartPanel } from './SpeedPaceChartPanel'
import { GearChartPanel } from './GearChartPanel'
import { ScatterChartPanel } from './ScatterChartPanel'
import { RunningSmoothnessChartPanel } from './RunningSmoothnessChartPanel'
import { RunningDynamicsChartPanel } from './RunningDynamicsChartPanel'
import { PedalDualChartPanel } from './PedalDualChartPanel'
import { PowerPhaseGaugePanel, computePowerPhaseAvg } from './PowerPhaseGaugePanel'
import { DecoChartPanel } from './DecoChartPanel'
import { DeveloperFieldChart, DEV_FIELD_COLOR } from './DeveloperFieldChart'

type ChartKey =
  | 'altitude'
  | 'heartRate'
  | 'speed'
  | 'power'
  | 'cadence'
  | 'temperature'
  | 'coreTemperature'
  | 'runningDynamics'
  | 'stepLength'
  | 'runningSmoothness'
  | 'powerPhase'
  | 'torqueEff'
  | 'pedalSm'
  | 'motorPower'
  | 'batteryLevel'
  | 'travelRange'
  | 'depth'
  | 'cycleLength'
  | 'grit'
  | 'flow'
  | 'gear'
  | 'potentialStamina'
  | 'staminaCurrent'
  | 'pressure'
  | 'decoTimeSeries'

interface ChartMeta {
  id: string
  label: string
  color: string
  tabKey: ChartKey | null
}

function getTabCharts(tab: string, sportType: string): ChartKey[] | null {
  if (tab === CHART_TAB.alles) return null // show all
  const isSwim = getSegmentGroup(sportType) === 'swim'
  switch (tab) {
    case CHART_TAB.uebersicht: {
      if (sportType === 'diving') return ['depth', 'heartRate', 'temperature']
      if (isSwim) return ['heartRate', 'cycleLength']
      return ['altitude', 'heartRate', 'speed']
    }
    case CHART_TAB.leistung: {
      const sg = getSegmentGroup(sportType)
      const charts: ChartKey[] = ['power', 'cadence']
      if (sg === 'swim' || sg === 'paddle') charts.push('cycleLength')
      if (sg === 'bike') charts.push('gear')
      return charts
    }
    case CHART_TAB.dynamik:
      return ['runningDynamics', 'stepLength', 'runningSmoothness']
    case CHART_TAB.pedal:
      return ['powerPhase', 'torqueEff', 'pedalSm']
    case CHART_TAB.electric:
      return ['motorPower', 'batteryLevel', 'travelRange']
    case CHART_TAB.tauchgang:
      return ['depth']
    case CHART_TAB.sensoren:
      return ['temperature', 'coreTemperature']
    case CHART_TAB.mtb:
      return ['grit', 'flow']
    case CHART_TAB.ausdauer:
      return ['potentialStamina', 'staminaCurrent']
    case CHART_TAB.barometer:
      return ['pressure']
    case CHART_TAB.deko:
      return ['depth', 'decoTimeSeries']
    case CHART_TAB.glucose:
      return []
    case CHART_TAB.developerFields:
      return []
    default:
      return null
  }
}

export interface ActivityChartsProps {
  streams: StreamPoint[]
  onHover: (index: number | null) => void
  onZoomChange?: (range: ZoomRange | null) => void
  sunriseAt?: string | null
  sunsetAt?: string | null
  splitMarkers?: SplitMarker[]
  /** Initial X-axis mode. Defaults to 'distance'. Pass 'time' for indoor/no-GPS activities. */
  defaultXMode?: XMode
  /** Distance range in km highlighted as a markArea in the elevation profile. */
  highlightRange?: { startKm: number; endKm: number } | null
  /** Speed/Pace toggle mode: 'speed' = km/h, 'pace' = min/km (inverted Y axis). */
  speedMode?: 'speed' | 'pace'
  /** Callback fired when the user toggles the speed/pace mode inside the chart panel. */
  onSpeedModeChange?: (mode: 'speed' | 'pace') => void
  /** Sport type used for tab-based chart filtering. */
  sportType?: string
  /** Active tab from ChartTabs. If set, only shows charts relevant to that tab. */
  activeTab?: string
  /** Gear-change events from the activity_events table. Only shown for bike activities. */
  gearEvents?: ActivityEvent[]
  /** Activity ID — required for the Deko tab (DiveDecoPanel). */
  activityId?: string
}

const batteryRange: [number, number] = [0, 100]

export function useActivityPanels(
  props: ActivityChartsProps,
  common: Omit<TimelinePanelProps, 'chartId'>,
  hoverIdx: number | null,
) {
  const { streams, sunriseAt, sunsetAt, speedMode, onSpeedModeChange, sportType, activeTab, gearEvents, activityId } =
    props
  const { data, unitOptions, xMode } = common
  const { t, i18n } = useTranslation()
  const language = currentLanguage(i18n.language)
  const segGroup = sportType ? getSegmentGroup(sportType) : 'generic'
  const altitudeValues = useMemo(
    () => convertFiniteValues(data.altitude, value => elevationToDisplayValue(value, unitOptions.units)),
    [data.altitude, unitOptions.units],
  )
  const temperatureValues = useMemo(
    () => convertFiniteValues(data.temperature, value => temperatureToDisplayValue(value, unitOptions.units)),
    [data.temperature, unitOptions.units],
  )
  const coreTemperatureValues = useMemo(
    () => convertFiniteValues(data.coreTemperature, value => temperatureToDisplayValue(value, unitOptions.units)),
    [data.coreTemperature, unitOptions.units],
  )
  const stepLengthValues = useMemo(
    () => convertFiniteValues(data.stepLength, value => elevationToDisplayValue(value, unitOptions.units)),
    [data.stepLength, unitOptions.units],
  )
  const travelRangeValues = useMemo(
    () => convertFiniteValues(data.travelRange, value => distanceToDisplayValue(value * 1000, unitOptions.units)),
    [data.travelRange, unitOptions.units],
  )
  const depthValues = useMemo(
    () => convertFiniteValues(data.depth, value => elevationToDisplayValue(value, unitOptions.units)),
    [data.depth, unitOptions.units],
  )
  const cycleLengthValues = useMemo(
    () => convertFiniteValues(data.cycleLength, value => elevationToDisplayValue(value, unitOptions.units)),
    [data.cycleLength, unitOptions.units],
  )

  const powerPhaseAvg = useMemo(() => computePowerPhaseAvg(streams), [streams])

  const sunMarkLines = useMemo(
    () => computeSunMarkLines(streams, data, xMode, sunriseAt, sunsetAt),
    [streams, data, xMode, sunriseAt, sunsetAt],
  )

  // Stable reference for gear points — prevents chart re-init on every render
  const gearPoints = useMemo(
    () => (gearEvents?.length ? computeGearData(streams, data, xMode, gearEvents) : []),
    [streams, data, xMode, gearEvents],
  )

  // Stable reference for deco extra series — prevents chart re-init on every hover
  // (inline object literal would be a new reference each render → setOption on every hover → lag + brush reset)
  const decoExtraSeries = useMemo(
    () =>
      hasValidData(data.decoStopM)
        ? [
            {
              values: convertFiniteValues(data.decoStopM, value => elevationToDisplayValue(value, unitOptions.units)),
              name: t('activityCharts.labels.decoDepth'),
              color: '#ef4444',
              lineStyle: { color: '#ef4444', width: 0 },
              areaStyle: { color: 'rgba(239,68,68,0.25)' },
              symbol: 'none',
              z: 1,
              connectNulls: true,
              silent: true,
            },
          ]
        : undefined,
    [data.decoStopM, t, unitOptions.units],
  )

  const powerExtraSeries = useMemo(
    () => (hasValidData(data.strydPower) ? [{ values: data.strydPower, name: 'Stryd', color: '#7c3aed' }] : undefined),
    [data.strydPower],
  )
  const tabCharts = activeTab ? getTabCharts(activeTab, sportType ?? '') : null
  const show = (key: ChartKey | null) => key === null || tabCharts === null || tabCharts.includes(key)

  const panels = new Map<string, ChartMeta & { node: React.ReactNode }>()
  function addPanel(meta: ChartMeta, node: React.ReactNode) {
    panels.set(meta.id, { ...meta, node })
  }

  function addLine(id: string, tabKey: ChartKey, options: LineOptions) {
    if (!hasValidData(options.values)) return
    addPanel(
      { id, tabKey, label: options.label, color: options.color.toLowerCase() },
      <ChartPanel chartId={id} {...common} {...options} />,
    )
  }

  const label = (field: FieldKey) => fieldLabel(field, sportType ?? '', language)
  const unit = (field: FieldKey) => fieldUnit(field, sportType ?? '', unitOptions)

  function addSpeed() {
    if (!hasValidData(data.speed)) return
    const mode = speedMode ?? defaultSpeedMode(sportType ?? '')
    const speedLabelText = mode === 'pace' ? t('activityCharts.labels.pace') : t('activityCharts.labels.speed')
    const speedColor = segGroup === 'foot' ? '#3b82f6' : '#f97316'
    addPanel(
      { id: 'speed', label: speedLabelText, color: speedColor, tabKey: 'speed' },
      <SpeedPaceChartPanel
        chartId="speed"
        {...common}
        speedMode={mode}
        onSpeedModeChange={onSpeedModeChange ?? (() => {})}
        sportType={sportType ?? ''}
      />,
    )
  }

  if (sportType !== 'diving')
    addLine('altitude', 'altitude', {
      label: label('altitude'),
      unit: unit('altitude'),
      color: '#22c55e',
      values: altitudeValues,
      decimals: 0,
      area: true,
      markLines: 'minmax',
      altitudeSmartY: true,
      showGradeColor: true,
      sunMarkLines,
    })
  // Foot sports put pace ahead of the other metrics in the default order.
  if (segGroup === 'foot') addSpeed()
  addLine('hr', 'heartRate', {
    label: label('heartRate'),
    unit: 'bpm',
    color: '#ef4444',
    values: data.heartRate,
    decimals: 0,
    markLines: 'max',
  })
  addLine('power', 'power', {
    label: label('power'),
    unit: 'W',
    color: '#a855f7',
    values: data.power,
    decimals: 0,
    extraSeries: powerExtraSeries,
  })
  addLine('cadence', 'cadence', {
    label: sportType ? label('cadence') : t('activityCharts.labels.cadence'),
    unit: sportType ? fieldUnit('cadence', sportType) : 'rpm',
    color: '#f97316',
    values: data.cadence,
    decimals: 0,
  })
  if (segGroup !== 'foot') addSpeed()
  addLine('temperature', 'temperature', {
    label: label('temperature'),
    unit: temperatureDisplayUnit(unitOptions.units),
    color: '#06b6d4',
    values: temperatureValues,
    decimals: 0,
    markLines: 'minmax',
  })
  addLine('core-temp', 'coreTemperature', {
    label: label('coreTemperature'),
    unit: temperatureDisplayUnit(unitOptions.units),
    color: '#f43f5e',
    values: coreTemperatureValues,
  })
  if (hasValidData(data.groundContactTime) || hasValidData(data.verticalOscillation))
    addPanel(
      {
        id: 'running-dynamics',
        label: t('activityCharts.labels.runningDynamics'),
        color: '#10b981',
        tabKey: 'runningDynamics',
      },
      <RunningDynamicsChartPanel chartId="running-dynamics" {...common} />,
    )

  addLine('step-length', 'stepLength', {
    label: label('stepLength'),
    unit: elevationInputUnit(unitOptions.units),
    color: '#0891b2',
    values: stepLengthValues,
  })
  if (hasValidData(data.runningSmoothness))
    addPanel(
      {
        id: 'running-smoothness',
        label: t('activityCharts.labels.runningSmoothness'),
        color: '#8b5cf6',
        tabKey: 'runningSmoothness',
      },
      <RunningSmoothnessChartPanel chartId="running-smoothness" {...common} />,
    )

  if (powerPhaseAvg)
    addPanel(
      { id: 'power-phase', label: t('activityCharts.labels.powerPhase'), color: '#ec4899', tabKey: 'powerPhase' },
      <PowerPhaseGaugePanel phaseData={powerPhaseAvg} streams={streams} hoverIdx={hoverIdx} />,
    )

  if (hasValidData(data.torqueEffL) || hasValidData(data.torqueEffR))
    addPanel(
      {
        id: 'torque-eff',
        label: t('activityCharts.labels.torqueEffectiveness'),
        color: '#ec4899',
        tabKey: 'torqueEff',
      },
      <PedalDualChartPanel
        chartId="torque-eff"
        {...common}
        leftValues={data.torqueEffL}
        rightValues={data.torqueEffR}
        leftLabel={label('torqueEffectivenessL')}
        rightLabel={label('torqueEffectivenessR')}
        leftColor="#EC4899"
        rightColor="#A855F7"
        tooltipTitle={t('activityCharts.labels.torqueEffectiveness')}
        leftTooltipSuffix={t('activityCharts.sides.left')}
        rightTooltipSuffix={t('activityCharts.sides.right')}
      />,
    )

  if (hasValidData(data.pedalSmL) || hasValidData(data.pedalSmR))
    addPanel(
      { id: 'pedal-sm', label: t('activityCharts.labels.pedalSmoothness'), color: '#a855f7', tabKey: 'pedalSm' },
      <PedalDualChartPanel
        chartId="pedal-sm"
        {...common}
        leftValues={data.pedalSmL}
        rightValues={data.pedalSmR}
        leftLabel={label('pedalSmoothnessL')}
        rightLabel={label('pedalSmoothnessR')}
        leftColor="#A855F7"
        rightColor="#8B5CF6"
        tooltipTitle={t('activityCharts.labels.pedalSmoothness')}
        leftTooltipSuffix={t('activityCharts.sides.left')}
        rightTooltipSuffix={t('activityCharts.sides.right')}
      />,
    )

  addLine('motor-power', 'motorPower', {
    label: label('motorPower'),
    unit: 'W',
    color: '#9333EA',
    values: data.motorPower,
    decimals: 0,
  })
  addLine('battery', 'batteryLevel', {
    label: label('batteryLevel'),
    unit: '%',
    color: '#22C55E',
    values: data.batteryLevel,
    decimals: 0,
    yAxisFixed: batteryRange,
  })
  addLine('travel-range', 'travelRange', {
    label: label('travelRange'),
    unit: unit('travelRange'),
    color: '#6B7280',
    values: travelRangeValues,
  })
  addLine('depth', 'depth', {
    label: label('depth'),
    unit: unit('depth'),
    color: '#3B82F6',
    values: depthValues,
    area: true,
    invertY: true,
    extraSeries: decoExtraSeries,
  })
  if ((segGroup === 'swim' || segGroup === 'paddle') && hasValidData(data.cycleLength)) {
    const cycleLengthLabel =
      segGroup === 'swim'
        ? t('activityCharts.labels.distancePerStroke')
        : t('activityCharts.labels.distancePerPaddleStroke')
    addPanel(
      { id: 'cycle-length', label: cycleLengthLabel, color: '#0ea5e9', tabKey: 'cycleLength' },
      <ScatterChartPanel
        chartId="cycle-length"
        {...common}
        values={cycleLengthValues}
        label={cycleLengthLabel}
        unit={elevationInputUnit(unitOptions.units)}
        color="#0EA5E9"
      />,
    )
  }

  if (gearPoints.length > 0)
    addPanel(
      { id: 'gear', label: t('activityCharts.labels.gearShifting'), color: '#94a3b8', tabKey: 'gear' },
      <GearChartPanel chartId="gear" {...common} gearPoints={gearPoints} />,
    )

  if (segGroup === 'bike') {
    addLine('grit', 'grit', { label: 'MTB Grit', unit: '', color: '#D97706', values: data.grit })
    addLine('flow', 'flow', { label: 'MTB Flow', unit: '', color: '#10B981', values: data.flow })
  }
  if (hasValidData(data.potentialStamina) || hasValidData(data.staminaCurrent))
    addPanel(
      { id: 'potentialStamina', label: 'Garmin Stamina', color: '#8b5cf6', tabKey: 'potentialStamina' },
      <PedalDualChartPanel
        chartId="potentialStamina"
        {...common}
        leftValues={data.potentialStamina}
        rightValues={data.staminaCurrent}
        leftLabel={label('potentialStamina')}
        rightLabel={label('staminaCurrent')}
        leftColor="#8B5CF6"
        rightColor="#EC4899"
        leftTooltipSuffix={t('activityCharts.sides.potential')}
        rightTooltipSuffix={t('activityCharts.sides.current')}
        tooltipTitle="Garmin Stamina"
      />,
    )

  if (!hasValidData(data.depth))
    addLine('pressure', 'pressure', { label: label('pressure'), unit: 'hPa', color: '#78716c', values: data.pressure })
  if (hasValidData(data.ndlMin) || hasValidData(data.cnsPct) || hasValidData(data.n2Pct))
    addPanel(
      { id: 'deco-ts', label: t('activityCharts.labels.decoData'), color: '#3b82f6', tabKey: 'decoTimeSeries' },
      <DecoChartPanel chartId="deco-ts" {...common} />,
    )

  addLine('po2', 'decoTimeSeries', { label: 'pO₂', unit: 'bar', color: '#f59e0b', values: data.po2 })
  const hasDekoData = streams.some(s => s.ndl_time_s != null || s.cns_load_pct != null)
  const hasDevFields = streams.some(s => s.developer_fields && Object.keys(s.developer_fields).length > 0)
  const showDekoPanel =
    (activeTab === CHART_TAB.deko || activeTab === CHART_TAB.alles) && activityId != null && hasDekoData
  const showDeveloperFieldsPanel =
    (activeTab === CHART_TAB.developerFields || activeTab === CHART_TAB.alles) && activityId != null && hasDevFields
  if (showDeveloperFieldsPanel && activityId != null) {
    addPanel(
      {
        id: 'developer-fields',
        label: t('activityCharts.labels.developerFields'),
        color: DEV_FIELD_COLOR,
        tabKey: null,
      },
      <DeveloperFieldChart {...common} chartId="developer-fields" activityId={activityId} streams={streams} />,
    )
  }

  const hasGlucoseData = streams.some(s => s.glucose_mg_dl != null)
  return { panels, show, segGroup, showDekoPanel, hasGlucoseData }
}
