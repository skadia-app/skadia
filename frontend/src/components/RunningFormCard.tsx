import { useQuery } from '@tanstack/react-query'
import type { TFunction } from 'i18next'
import { useTranslation } from 'react-i18next'
import type { Activity } from '@/api/types'
import { fetchRunningFormBaseline, type RunningFormBaseline } from '@/api/analytics'
import { fmtNumber } from '@/lib/format'

// ── Label constants (i18n-ready) ──────────────────────────────────────────────

const LABELS = {
  dutyFactor: 'Duty Factor',
  verticalRatio: 'Vertical Ratio',
  gctAsymmetry: 'GCT-Asymmetrie',
  fatigueIndex: 'Fatigue Index',
  fatigueVR: 'Fatigue VR',
}

const CARD_KEY = 'analyticsHealthInsights.runningFormCard'

// ── Color helpers ─────────────────────────────────────────────────────────────

const COLOR_GREEN = 'text-green-600 dark:text-green-400'
const COLOR_AMBER = 'text-amber-500 dark:text-amber-400'
const COLOR_RED = 'text-red-500 dark:text-red-400'

// Baseline-relative coloring: lower values are better for DF, VR, asymmetry
// deviation = (value - baseline) / baseline * 100
// < -5%  → green (better than baseline)
// ±5%    → amber (neutral)
// > +5%  → red (worse than baseline)
function baselineRelativeColor(value: number, baseline: number): string {
  const deviation = ((value - baseline) / baseline) * 100
  if (deviation < -5) return COLOR_GREEN
  if (deviation <= 5) return COLOR_AMBER
  return COLOR_RED
}

function baselineTooltip(value: number, baseline: number, t: TFunction): string {
  const deviation = ((value - baseline) / baseline) * 100
  const absPct = fmtNumber(Math.abs(deviation), 1)
  if (deviation < -5) return t(`${CARD_KEY}.tooltipBetter`, { pct: absPct })
  if (deviation > 5) return t(`${CARD_KEY}.tooltipWorse`, { pct: absPct })
  return t(`${CARD_KEY}.tooltipNeutral`, { pct: absPct })
}

// Static fallback colors (used when no baseline available)
function dutyFactorColorStatic(val: number): string {
  if (val < 0.3) return COLOR_GREEN
  if (val <= 0.4) return COLOR_AMBER
  return COLOR_RED
}

function verticalRatioColorStatic(val: number): string {
  if (val < 0.08) return COLOR_GREEN
  if (val <= 0.1) return COLOR_AMBER
  return COLOR_RED
}

function gctAsymmetryColorStatic(val: number): string {
  if (val < 3) return COLOR_GREEN
  if (val <= 6) return COLOR_AMBER
  return COLOR_RED
}

// Magnitude-based fatigue coloring — positive = deterioration, negative = improvement
// < 5% (either direction) → green; 5–15% → amber; > 15% → red; negative → green
function fatigueColor(val: number): string {
  if (val <= 0) return COLOR_GREEN // negative = improvement
  if (val < 5) return COLOR_GREEN
  if (val <= 15) return COLOR_AMBER
  return COLOR_RED
}

// Determine if baseline is usable (≥3 activities with all fields present)
function isBaselineUsable(baseline: RunningFormBaseline | undefined): boolean {
  if (!baseline) return false
  return baseline.activity_count >= 3
}

// ── Tier badge ────────────────────────────────────────────────────────────────

function TierBadge({ tier, label }: { tier: number; label: string }) {
  const styles: Record<number, string> = {
    1: 'bg-blue-50 text-blue-700 border-blue-200 dark:bg-blue-950/40 dark:text-blue-400 dark:border-blue-800',
    2: 'bg-violet-50 text-violet-700 border-violet-200 dark:bg-violet-950/40 dark:text-violet-400 dark:border-violet-800',
    3: 'bg-emerald-50 text-emerald-700 border-emerald-200 dark:bg-emerald-950/40 dark:text-emerald-400 dark:border-emerald-800',
  }
  return (
    <span
      className={`inline-flex items-center rounded border px-1.5 py-0.5 text-[10px] font-semibold tracking-wide ${styles[tier] ?? ''}`}
    >
      {label}
    </span>
  )
}

// ── Individual metric tile ────────────────────────────────────────────────────

interface MetricTileProps {
  label: string
  value: string
  colorClass: string
  tooltip?: string
}

function MetricTile({ label, value, colorClass, tooltip }: MetricTileProps) {
  return (
    <div
      className="flex flex-col gap-0.5 rounded-lg border border-neutral-200 dark:border-neutral-800 bg-white dark:bg-neutral-900 px-3 py-2 min-w-[100px]"
      title={tooltip}
    >
      <span className="text-[10px] font-medium text-neutral-500 dark:text-neutral-400 uppercase tracking-wide whitespace-nowrap">
        {label}
      </span>
      <span className={`text-sm font-semibold tabular-nums ${colorClass}`}>{value}</span>
    </div>
  )
}

// ── Main component ────────────────────────────────────────────────────────────

interface RunningFormCardProps {
  activity: Activity
}

export function RunningFormCard({ activity }: RunningFormCardProps) {
  const { t } = useTranslation()
  const tier = activity.running_form_tier
  const hasRunningForm = tier != null && tier >= 1

  // Hooks run on every render; the early return comes after them.
  const { data: baseline } = useQuery({
    queryKey: ['running-form-baseline'],
    queryFn: fetchRunningFormBaseline,
    staleTime: 5 * 60 * 1000, // 5 minutes
    enabled: hasRunningForm,
  })

  if (!hasRunningForm) return null

  const usable = isBaselineUsable(baseline)

  const dutyFactor = activity.running_form_duty_factor
  const verticalRatio = activity.running_form_vertical_ratio
  const gctAsymmetry = activity.running_form_gct_asymmetry_pct
  const fatigueDuty = activity.running_form_fatigue_duty
  const fatigueVR = activity.running_form_fatigue_vr

  // Generic helpers: delegate to baseline-relative logic when baseline is usable,
  // otherwise fall through to the static threshold function.
  function metricColor(val: number, baselineVal: number | null | undefined, staticFn: (v: number) => string): string {
    if (usable && baselineVal != null) return baselineRelativeColor(val, baselineVal)
    return staticFn(val)
  }

  function metricTooltip(val: number, baselineVal: number | null | undefined): string {
    if (usable && baselineVal != null) return baselineTooltip(val, baselineVal, t)
    return t(`${CARD_KEY}.tooltipAbsolute`)
  }

  return (
    <div className="rounded-lg border border-neutral-200 dark:border-neutral-800 bg-white dark:bg-neutral-900 p-3 space-y-2">
      {/* Header */}
      <div className="flex items-center justify-between gap-2">
        <span className="text-xs font-semibold text-neutral-700 dark:text-neutral-300 uppercase tracking-wide">
          {t(`${CARD_KEY}.title`)}
        </span>
        <TierBadge tier={tier} label={t(`${CARD_KEY}.tier`, { tier })} />
      </div>

      {/* Tiles — responsive wrap */}
      <div className="flex flex-wrap gap-2">
        {/* Tier 1: Duty Factor — always shown */}
        {dutyFactor != null && (
          <MetricTile
            label={LABELS.dutyFactor}
            value={fmtNumber(dutyFactor, 2)}
            colorClass={metricColor(dutyFactor, baseline?.duty_factor_median, dutyFactorColorStatic)}
            tooltip={metricTooltip(dutyFactor, baseline?.duty_factor_median)}
          />
        )}

        {/* Tier 2+: Vertical Ratio */}
        {tier >= 2 && verticalRatio != null && (
          <MetricTile
            label={LABELS.verticalRatio}
            value={fmtNumber(verticalRatio, 3)}
            colorClass={metricColor(verticalRatio, baseline?.vertical_ratio_median, verticalRatioColorStatic)}
            tooltip={metricTooltip(verticalRatio, baseline?.vertical_ratio_median)}
          />
        )}

        {/* Tier 3: GCT Asymmetry */}
        {tier >= 3 && gctAsymmetry != null && (
          <MetricTile
            label={LABELS.gctAsymmetry}
            value={`${fmtNumber(gctAsymmetry, 1)}%`}
            colorClass={metricColor(gctAsymmetry, baseline?.gct_asymmetry_median, gctAsymmetryColorStatic)}
            tooltip={metricTooltip(gctAsymmetry, baseline?.gct_asymmetry_median)}
          />
        )}

        {/* Fatigue Index (Duty Factor) — show when available */}
        {fatigueDuty != null && (
          <MetricTile
            label={LABELS.fatigueIndex}
            value={fatigueDuty >= 0 ? `+${fmtNumber(fatigueDuty, 1)}%` : `${fmtNumber(fatigueDuty, 1)}%`}
            colorClass={fatigueColor(fatigueDuty)}
          />
        )}

        {/* Fatigue VR — show at Tier 2+ when available */}
        {tier >= 2 && fatigueVR != null && (
          <MetricTile
            label={LABELS.fatigueVR}
            value={fatigueVR >= 0 ? `+${fmtNumber(fatigueVR, 1)}%` : `${fmtNumber(fatigueVR, 1)}%`}
            colorClass={fatigueColor(fatigueVR)}
          />
        )}
      </div>
    </div>
  )
}
