import { useMemo, useRef, useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { useSearchParams } from 'react-router-dom'
import type { StreamPoint } from '@/api/types'

export const CHART_TAB = {
  alles: 'alles',
  uebersicht: 'uebersicht',
  leistung: 'leistung',
  dynamik: 'dynamik',
  pedal: 'pedal',
  electric: 'electric',
  tauchgang: 'tauchgang',
  deko: 'deko',
  sensoren: 'sensoren',
  mtb: 'mtb',
  ausdauer: 'ausdauer',
  barometer: 'barometer',
  glucose: 'glucose',
  developerFields: 'developer-fields',
} as const

export type ChartTabValue = (typeof CHART_TAB)[keyof typeof CHART_TAB]

interface TabDef {
  value: string
  label: string
  visible: boolean
}

interface Props {
  streams: StreamPoint[]
  children: (activeTab: string) => React.ReactNode
}

export function ChartTabs({ streams, children }: Props) {
  const { t } = useTranslation()
  const [searchParams, setSearchParams] = useSearchParams()
  const activeTab = searchParams.get('tab') ?? CHART_TAB.alles

  const visibleTabs = useMemo(() => {
    const tabs: TabDef[] = [
      { value: CHART_TAB.alles, label: t('activityDetail.chartTabs.all'), visible: true },
      { value: CHART_TAB.uebersicht, label: t('activityDetail.chartTabs.overview'), visible: true },
      {
        value: CHART_TAB.leistung,
        label: t('activityDetail.chartTabs.power'),
        visible: streams.some(s => s.power_w != null),
      },
      {
        value: CHART_TAB.dynamik,
        label: t('activityDetail.chartTabs.dynamics'),
        visible: streams.some(s => s.ground_contact_time_ms != null),
      },
      {
        value: CHART_TAB.pedal,
        label: t('activityDetail.chartTabs.pedalAnalytics'),
        visible: streams.some(s => s.left_torque_effectiveness_pct != null),
      },
      {
        value: CHART_TAB.electric,
        label: t('activityDetail.chartTabs.eBike'),
        visible: streams.some(s => s.motor_power_w != null),
      },
      {
        value: CHART_TAB.tauchgang,
        label: t('activityDetail.chartTabs.dive'),
        visible: streams.some(s => s.depth_m != null),
      },
      {
        value: CHART_TAB.deko,
        label: t('activityDetail.chartTabs.deco'),
        visible: streams.some(s => s.ndl_time_s != null || s.cns_load_pct != null || (s.po2 != null && s.po2 > 0)),
      },
      {
        value: CHART_TAB.sensoren,
        label: t('activityDetail.chartTabs.sensors'),
        visible: streams.some(s => s.core_temperature_c != null),
      },
      {
        value: CHART_TAB.barometer,
        label: t('activityDetail.chartTabs.barometer'),
        visible: streams.some(s => s.absolute_pressure_pa != null) && !streams.some(s => s.depth_m != null),
      },
      {
        value: CHART_TAB.mtb,
        label: t('activityDetail.chartTabs.mtb'),
        visible: streams.some(s => s.grit != null || s.flow != null),
      },
      {
        value: CHART_TAB.ausdauer,
        label: t('activityDetail.chartTabs.endurance'),
        visible: streams.some(s => s.potential_stamina != null),
      },
      {
        value: CHART_TAB.glucose,
        label: t('activityDetail.chartTabs.glucose'),
        visible: streams.some(s => s.glucose_mg_dl != null),
      },
      {
        value: CHART_TAB.developerFields,
        label: t('activityDetail.chartTabs.developerFields'),
        visible: streams.some(s => s.developer_fields != null && Object.keys(s.developer_fields as object).length > 0),
      },
    ]
    return tabs.filter(t => t.visible)
  }, [streams, t])
  const showTabs = visibleTabs.length > 2

  const handleTabChange = (value: string) => {
    const next = new URLSearchParams(searchParams)
    if (value === CHART_TAB.alles) {
      next.delete('tab')
    } else {
      next.set('tab', value)
    }
    setSearchParams(next, { replace: true })
  }

  const validTab = visibleTabs.find(t => t.value === activeTab) ? activeTab : CHART_TAB.alles

  const stickyRef = useRef<HTMLDivElement>(null)
  const [tabsHeight, setTabsHeight] = useState(44)

  useEffect(() => {
    const el = stickyRef.current
    if (!el) return
    const observer = new ResizeObserver(entries => {
      const height = entries[0]?.borderBoxSize[0]?.blockSize
      if (height != null) setTabsHeight(height)
    })
    observer.observe(el)
    return () => observer.disconnect()
  }, [])

  if (!showTabs) return <>{children(CHART_TAB.alles)}</>

  return (
    // --chart-tabs-height is read by ActivityCharts to offset its own sticky header
    <div style={{ '--chart-tabs-height': `${tabsHeight}px` } as React.CSSProperties}>
      <Tabs value={validTab} onValueChange={handleTabChange}>
        <div
          ref={stickyRef}
          className="sticky top-14 z-40 bg-white dark:bg-neutral-950 -mx-4 px-4 sm:-mx-6 sm:px-6 pb-2"
        >
          <TabsList>
            {visibleTabs.map(t => (
              <TabsTrigger key={t.value} value={t.value}>
                {t.label}
              </TabsTrigger>
            ))}
          </TabsList>
        </div>
        <div className="mt-2">{children(validTab)}</div>
      </Tabs>
    </div>
  )
}
