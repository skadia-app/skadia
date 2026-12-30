import { useTranslation } from 'react-i18next'
import type { FusionActivityInfo } from '@/pages/FusionPage'
import type { UnitFormatters } from '@/lib/useUnitFormatters'
import { useUnitFormatters } from '@/lib/useUnitFormatters'

// ── Field key constants ────────────────────────────────────────────────────────

export const FUSION_FIELDS = {
  GPS: 'gps',
  HR: 'hr',
  POWER: 'power',
  ALTITUDE: 'altitude',
  CADENCE: 'cadence',
  TEMPERATURE: 'temperature',
  SPEED: 'speed',
  GCT: 'gct',
  VERTICAL_OSCILLATION: 'vertical_oscillation',
  STANCE_TIME: 'stance_time',
  STEP_LENGTH: 'step_length',
  LEFT_RIGHT_BALANCE: 'left_right_balance',
  TORQUE_EFFECTIVENESS_L: 'torque_effectiveness_l',
  TORQUE_EFFECTIVENESS_R: 'torque_effectiveness_r',
  PEDAL_SMOOTHNESS_L: 'pedal_smoothness_l',
  PEDAL_SMOOTHNESS_R: 'pedal_smoothness_r',
} as const

// ── Meta-field keys (title / tags live outside fieldMap, but share the table UI) ─

export const META_TITLE_KEY = '__meta_title__'
export const META_TAGS_KEY = '__meta_tags__'

// ── Field definitions ─────────────────────────────────────────────────────────

type FieldCategory = 'meta' | 'core' | 'running' | 'pedal'

interface FieldDef {
  key: string
  labelKey: string
  category: FieldCategory
  hasKey: keyof FusionActivityInfo | null
  allowFuse: boolean
  getDisplay?: (a: FusionActivityInfo, formatDistance: UnitFormatters['formatDistance']) => string
}

const FIELDS: FieldDef[] = [
  {
    key: META_TITLE_KEY,
    labelKey: 'workshopOperations.fusion.fieldTable.fields.title',
    category: 'meta',
    hasKey: null,
    allowFuse: false,
  },
  {
    key: META_TAGS_KEY,
    labelKey: 'workshopOperations.fusion.fieldTable.fields.tags',
    category: 'meta',
    hasKey: null,
    allowFuse: true,
  },
  {
    key: FUSION_FIELDS.GPS,
    labelKey: 'workshopOperations.fusion.fieldTable.fields.gpsTrack',
    category: 'core',
    hasKey: 'has_gps',
    allowFuse: true,
    getDisplay: (a, formatDistance) => formatDistance(a.distance_m),
  },
  {
    key: FUSION_FIELDS.HR,
    labelKey: 'workshopOperations.fusion.fieldTable.fields.heartRate',
    category: 'core',
    hasKey: 'has_hr',
    allowFuse: false,
  },
  {
    key: FUSION_FIELDS.POWER,
    labelKey: 'workshopOperations.fusion.fieldTable.fields.power',
    category: 'core',
    hasKey: 'has_power',
    allowFuse: false,
  },
  {
    key: FUSION_FIELDS.ALTITUDE,
    labelKey: 'workshopOperations.fusion.fieldTable.fields.elevationProfile',
    category: 'core',
    hasKey: 'has_altitude',
    allowFuse: false,
  },
  {
    key: FUSION_FIELDS.CADENCE,
    labelKey: 'workshopOperations.fusion.fieldTable.fields.cadence',
    category: 'core',
    hasKey: 'has_cadence',
    allowFuse: false,
  },
  {
    key: FUSION_FIELDS.TEMPERATURE,
    labelKey: 'workshopOperations.fusion.fieldTable.fields.temperature',
    category: 'core',
    hasKey: 'has_temperature',
    allowFuse: false,
  },
  {
    key: FUSION_FIELDS.SPEED,
    labelKey: 'workshopOperations.fusion.fieldTable.fields.speed',
    category: 'core',
    hasKey: 'has_gps',
    allowFuse: false,
  },
  {
    key: FUSION_FIELDS.GCT,
    labelKey: 'workshopOperations.fusion.fieldTable.fields.groundContactTime',
    category: 'running',
    hasKey: 'has_running_dynamics',
    allowFuse: false,
  },
  {
    key: FUSION_FIELDS.VERTICAL_OSCILLATION,
    labelKey: 'workshopOperations.fusion.fieldTable.fields.verticalOscillation',
    category: 'running',
    hasKey: 'has_running_dynamics',
    allowFuse: false,
  },
  {
    key: FUSION_FIELDS.STANCE_TIME,
    labelKey: 'workshopOperations.fusion.fieldTable.fields.stanceTime',
    category: 'running',
    hasKey: 'has_running_dynamics',
    allowFuse: false,
  },
  {
    key: FUSION_FIELDS.STEP_LENGTH,
    labelKey: 'workshopOperations.fusion.fieldTable.fields.stepLength',
    category: 'running',
    hasKey: 'has_running_dynamics',
    allowFuse: false,
  },
  {
    key: FUSION_FIELDS.LEFT_RIGHT_BALANCE,
    labelKey: 'workshopOperations.fusion.fieldTable.fields.leftRightBalance',
    category: 'running',
    hasKey: 'has_running_dynamics',
    allowFuse: false,
  },
  {
    key: FUSION_FIELDS.TORQUE_EFFECTIVENESS_L,
    labelKey: 'workshopOperations.fusion.fieldTable.fields.torqueEffectivenessLeft',
    category: 'pedal',
    hasKey: 'has_power',
    allowFuse: false,
  },
  {
    key: FUSION_FIELDS.TORQUE_EFFECTIVENESS_R,
    labelKey: 'workshopOperations.fusion.fieldTable.fields.torqueEffectivenessRight',
    category: 'pedal',
    hasKey: 'has_power',
    allowFuse: false,
  },
  {
    key: FUSION_FIELDS.PEDAL_SMOOTHNESS_L,
    labelKey: 'workshopOperations.fusion.fieldTable.fields.pedalSmoothnessLeft',
    category: 'pedal',
    hasKey: 'has_power',
    allowFuse: false,
  },
  {
    key: FUSION_FIELDS.PEDAL_SMOOTHNESS_R,
    labelKey: 'workshopOperations.fusion.fieldTable.fields.pedalSmoothnessRight',
    category: 'pedal',
    hasKey: 'has_power',
    allowFuse: false,
  },
]

export const CORE_FUSION_FIELDS = FIELDS.filter(field => field.category === 'core')

/** Whether the source has the data of the field; title and tags need none. */
export function sourceHasField(source: Partial<FusionActivityInfo>, key: string): boolean {
  const flag = FIELDS.find(field => field.key === key)?.hasKey
  return flag == null || !!source[flag]
}

// ── Category divider rows ─────────────────────────────────────────────────────

const CATEGORY_LABEL_KEYS: Record<FieldCategory, string | null> = {
  meta: 'workshopOperations.fusion.fieldTable.categories.meta',
  core: null, // no divider for core — meta divider separates visually
  running: 'workshopOperations.fusion.fieldTable.categories.running',
  pedal: 'workshopOperations.fusion.fieldTable.categories.pedal',
}

// ── Color pill helper ─────────────────────────────────────────────────────────

function colorPillStyle(hex: string): { background: string; color: string } {
  // Generate a light tint from the hex color
  // We approximate by returning inline style using the original hex with opacity
  return { background: `${hex}22`, color: hex }
}

// ── Props ─────────────────────────────────────────────────────────────────────

interface FusionFieldTableProps {
  activities: FusionActivityInfo[]
  fieldMap: Record<string, string>
  onFieldChange: (field: string, sourceId: string) => void
  // Meta selections live outside fieldMap (semantic: not stream merges).
  titleSource: string | null
  onTitleChange: (sourceId: string) => void
  // tagsSelection: either a source UUID (= tags from that source), or "fuse" (= merge all).
  tagsSelection: string | null
  onTagsChange: (selection: string) => void
}

// ── Component ─────────────────────────────────────────────────────────────────

export default function FusionFieldTable({
  activities,
  fieldMap,
  onFieldChange,
  titleSource,
  onTitleChange,
  tagsSelection,
  onTagsChange,
}: FusionFieldTableProps) {
  const { t } = useTranslation()
  const { formatDistance } = useUnitFormatters()
  const manyColumns = activities.length > 4
  // The field names stay in place while the sources scroll sideways. They need an
  // opaque background; the category rows lay their tint over it.
  const nameCell = 'sticky left-0 z-10'

  // Track which category dividers have been rendered
  const renderedDividers = new Set<FieldCategory>()

  // Resolve the selected source ID + change handler for each field, unified so
  // meta rows (title/tags) and stream fields share the same rendering code.
  const selectionFor = (field: FieldDef): { selected: string | undefined; onChange: (sourceId: string) => void } => {
    if (field.key === META_TITLE_KEY) return { selected: titleSource ?? undefined, onChange: onTitleChange }
    if (field.key === META_TAGS_KEY) return { selected: tagsSelection ?? undefined, onChange: onTagsChange }
    return { selected: fieldMap[field.key], onChange: (id: string) => onFieldChange(field.key, id) }
  }

  const rows: React.ReactNode[] = []

  for (const field of FIELDS) {
    // Insert a category divider on the first field of each category that has a label.
    // Categories without a label (currently: 'core') render no divider.
    const catLabelKey = CATEGORY_LABEL_KEYS[field.category]
    if (catLabelKey && !renderedDividers.has(field.category)) {
      renderedDividers.add(field.category)
      const isExpandable = field.category === 'running' || field.category === 'pedal'
      rows.push(
        <tr
          key={`divider-${field.category}`}
          className="border-b border-neutral-100 dark:border-neutral-800 bg-blue-50/30 dark:bg-blue-900/10"
        >
          <td
            className={`${nameCell} bg-white bg-linear-to-r from-blue-50/30 to-blue-50/30 dark:bg-neutral-900 dark:from-blue-900/10 dark:to-blue-900/10 py-2.5 font-medium text-blue-700 dark:text-blue-400 text-xs`}
          >
            {t(catLabelKey)}
          </td>
          <td colSpan={activities.length + 1} className="py-2.5 text-xs text-blue-600 dark:text-blue-500 text-center">
            {isExpandable ? t('workshopOperations.fusion.fieldTable.advancedFields') : ''}
          </td>
        </tr>,
      )
    }

    const { selected, onChange } = selectionFor(field)
    const isCategoryField = field.category === 'running' || field.category === 'pedal'

    rows.push(
      <tr
        key={field.key}
        className="border-b border-neutral-100 dark:border-neutral-800 hover:bg-neutral-50 dark:hover:bg-neutral-800/30 transition-colors"
      >
        <td
          className={`${nameCell} bg-white dark:bg-neutral-900 py-2 pr-4 font-medium text-xs ${isCategoryField ? 'pl-4 text-neutral-500 dark:text-neutral-400' : 'text-neutral-700 dark:text-neutral-300'}`}
        >
          {t(field.labelKey)}
        </td>
        {activities.map(a => {
          const hasData = sourceHasField(a, field.key)
          const isSelected = selected === a.id
          return (
            <td key={a.id} className="text-center py-2 px-2">
              <label
                className={`inline-flex flex-col items-center gap-1 ${
                  hasData ? 'cursor-pointer' : 'opacity-30 cursor-not-allowed'
                }`}
              >
                <input
                  type="radio"
                  name={`field-${field.key}`}
                  value={a.id}
                  checked={isSelected}
                  disabled={!hasData}
                  onChange={() => hasData && onChange(a.id)}
                  className="accent-accent-DEFAULT"
                />
                {field.getDisplay && (
                  <span className="text-xs text-neutral-400">
                    {hasData ? field.getDisplay(a, formatDistance) : '—'}
                  </span>
                )}
              </label>
            </td>
          )
        })}
        {/* Fuse column */}
        <td className="text-center py-2 px-2">
          {field.allowFuse ? (
            <label className="inline-flex flex-col items-center gap-1 cursor-pointer">
              <input
                type="radio"
                name={`field-${field.key}`}
                value="fuse"
                checked={selected === 'fuse'}
                onChange={() => onChange('fuse')}
                className="accent-accent-DEFAULT"
              />
              <span className="text-xs text-accent-DEFAULT font-medium">
                {t('workshopOperations.fusion.fieldTable.fuseOption')}
              </span>
            </label>
          ) : (
            <span className="text-neutral-200 dark:text-neutral-700 text-xs">—</span>
          )}
        </td>
      </tr>,
    )
  }

  return (
    <div className="overflow-x-auto">
      <table className={`w-full text-sm ${manyColumns ? 'min-w-[700px]' : ''}`}>
        <thead>
          <tr className="border-b border-neutral-200 dark:border-neutral-700">
            <th
              className={`${nameCell} bg-white dark:bg-neutral-900 text-left py-2 pr-4 font-medium text-neutral-600 dark:text-neutral-400 w-36 text-xs`}
            >
              {t('workshopOperations.fusion.fieldTable.headers.field')}
            </th>
            {activities.map(a => (
              <th key={a.id} className="text-center py-2 px-2 font-medium">
                <div className="flex flex-col items-center gap-1">
                  <span
                    className="inline-block px-2 py-0.5 rounded-full text-xs font-semibold"
                    style={colorPillStyle(a.color)}
                  >
                    {a.label}
                  </span>
                  {a.deviceLabel && (
                    <span className="text-[10px] font-normal text-neutral-400 dark:text-neutral-500 whitespace-nowrap">
                      {a.deviceLabel}
                    </span>
                  )}
                </div>
              </th>
            ))}
            <th className="text-center py-2 px-2 font-medium text-neutral-600 dark:text-neutral-400 text-xs w-16">
              {t('workshopOperations.fusion.fieldTable.headers.fuse')}
            </th>
          </tr>
        </thead>
        <tbody>{rows}</tbody>
      </table>
    </div>
  )
}
