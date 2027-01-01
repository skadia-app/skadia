import { useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import VisibilityAccessField from './VisibilityAccessField'
import { placeKindLabel, regionKindLabel } from './targetLabels'
import type { TargetGeometry, TargetPlaceKind, TargetRegionKind, TargetVisibility } from '@/api/targetObjects'
import { NO_DICTATION } from '@/lib/dictation/textField'

type EditorMode = 'place' | 'region'

export interface PlaceRegionEditorValue {
  mode: EditorMode
  name: string
  kind: TargetPlaceKind | TargetRegionKind
  geometry: TargetGeometry
  visibility: TargetVisibility
  access_scope_id?: string | null
}

/** The fields that differ from the initial value. */
export type PlaceRegionEditorChanges = Partial<Omit<PlaceRegionEditorValue, 'mode'>>

interface PlaceRegionEditorProps {
  mode: EditorMode
  onSubmit: (value: PlaceRegionEditorValue, changes: PlaceRegionEditorChanges) => void
  initialValue?: PlaceRegionEditorChanges
  busy?: boolean
  submitLabel?: string
  /** The groups of fields the user may change; all by default. */
  fields?: { metadata: boolean; geometry: boolean; visibility: boolean }
  /** Choices for the visibility; all by default. */
  visibilityOptions?: TargetVisibility[]
}

const PLACE_KIND_OPTIONS: TargetPlaceKind[] = [
  'custom',
  'private_place',
  'poi',
  'entrance',
  'parking',
  'summit',
  'pass',
  'water',
  'settlement',
  'amenity',
]

const REGION_KIND_OPTIONS: TargetRegionKind[] = [
  'custom',
  'private_area',
  'public_pool',
  'venue_area',
  'privacy_zone_mirror',
  'admin_area',
  'protected_area',
]

const ALL_FIELDS = { metadata: true, geometry: true, visibility: true }

const DEFAULT_POINT = '{ "type": "Point", "coordinates": [10.0, 47.0] }'
const DEFAULT_POLYGON =
  '{ "type": "Polygon", "coordinates": [[[10.0,47.0],[10.01,47.0],[10.01,47.01],[10.0,47.01],[10.0,47.0]]] }'

export default function PlaceRegionEditor({
  mode,
  onSubmit,
  initialValue,
  busy = false,
  submitLabel,
  fields = ALL_FIELDS,
  visibilityOptions,
}: PlaceRegionEditorProps) {
  const { t } = useTranslation()
  // What the user started from, even if the object is loaded again meanwhile.
  const [initial] = useState(initialValue)
  const [name, setName] = useState(initialValue?.name ?? '')
  const [kind, setKind] = useState<TargetPlaceKind | TargetRegionKind>(initialValue?.kind ?? 'custom')
  const [geometryText, setGeometryText] = useState(() => {
    if (initialValue?.geometry) return JSON.stringify(initialValue.geometry, null, 2)
    return mode === 'place' ? DEFAULT_POINT : DEFAULT_POLYGON
  })
  const [visibility, setVisibility] = useState<TargetVisibility>(initialValue?.visibility ?? 'private')
  const [accessScopeId, setAccessScopeId] = useState<string | null>(initialValue?.access_scope_id ?? null)
  const [error, setError] = useState<string | null>(null)

  const kindOptions = useMemo(() => (mode === 'place' ? PLACE_KIND_OPTIONS : REGION_KIND_OPTIONS), [mode])

  return (
    <form
      className="space-y-4 rounded-lg border border-neutral-200 p-4 dark:border-neutral-800"
      onSubmit={event => {
        event.preventDefault()
        setError(null)
        let geometry: TargetGeometry
        try {
          geometry = JSON.parse(geometryText) as TargetGeometry
        } catch {
          setError(t('targetObjects.editor.invalidJson'))
          return
        }
        const normalized = normalizeGeometryForMode(mode, geometry)
        if (typeof normalized === 'string') {
          setError(t(normalized))
          return
        }
        const value = { name, kind, geometry: normalized, visibility, access_scope_id: accessScopeId }
        onSubmit({ mode, ...value }, changedFields(value, initial))
      }}
    >
      {fields.metadata && (
        <div className="grid gap-3 sm:grid-cols-2">
          <label className="block">
            <span className="mb-1 block text-sm font-medium text-neutral-700 dark:text-neutral-200">
              {t('targetObjects.editor.name')}
            </span>
            <input
              value={name}
              onChange={event => setName(event.target.value)}
              required
              className="w-full rounded-md border border-neutral-300 bg-white px-3 py-2 text-sm dark:border-neutral-700 dark:bg-neutral-900"
            />
          </label>
          <label className="block">
            <span className="mb-1 block text-sm font-medium text-neutral-700 dark:text-neutral-200">
              {t('targetObjects.editor.type')}
            </span>
            <select
              value={kind}
              onChange={event => setKind(event.target.value as TargetPlaceKind | TargetRegionKind)}
              className="w-full rounded-md border border-neutral-300 bg-white px-3 py-2 text-sm dark:border-neutral-700 dark:bg-neutral-900"
            >
              {kindOptions.map(option => (
                <option key={option} value={option}>
                  {mode === 'place' ? placeKindLabel(option, t) : regionKindLabel(option, t)}
                </option>
              ))}
            </select>
          </label>
        </div>
      )}

      {fields.visibility && (
        <VisibilityAccessField
          visibility={visibility}
          accessScopeId={accessScopeId}
          options={visibilityOptions}
          onChange={next => {
            setVisibility(next.visibility)
            setAccessScopeId(next.access_scope_id ?? null)
          }}
        />
      )}

      {fields.geometry && (
        <label className="block">
          <span className="mb-1 block text-sm font-medium text-neutral-700 dark:text-neutral-200">
            {t('targetObjects.editor.geometry')}
          </span>
          <textarea
            value={geometryText}
            onChange={event => setGeometryText(event.target.value)}
            rows={mode === 'place' ? 3 : 5}
            {...NO_DICTATION}
            className="w-full rounded-md border border-neutral-300 bg-white px-3 py-2 font-mono text-xs dark:border-neutral-700 dark:bg-neutral-900"
          />
        </label>
      )}

      {error && <p className="text-sm text-red-600 dark:text-red-400">{error}</p>}

      <button
        type="submit"
        disabled={busy || (fields.visibility && visibility === 'shared' && !accessScopeId)}
        className="rounded-md bg-accent-DEFAULT px-4 py-2 text-sm font-medium text-white disabled:cursor-not-allowed disabled:opacity-50"
      >
        {busy
          ? t('targetObjects.editor.saving')
          : (submitLabel ??
            (mode === 'place' ? t('targetObjects.editor.savePlace') : t('targetObjects.editor.saveRegion')))}
      </button>
    </form>
  )
}

function normalizeGeometryForMode(mode: EditorMode, geometry: TargetGeometry): TargetGeometry | string {
  if (mode === 'place') {
    if (geometry?.type !== 'Point') return 'targetObjects.editor.invalidPoint'
    return geometry
  }
  if (geometry?.type === 'MultiPolygon') return geometry
  if (geometry?.type === 'Polygon') {
    return { type: 'MultiPolygon', coordinates: [geometry.coordinates] }
  }
  return 'targetObjects.editor.invalidRegion'
}

function changedFields(
  value: Omit<PlaceRegionEditorValue, 'mode'>,
  initial: PlaceRegionEditorChanges | undefined,
): PlaceRegionEditorChanges {
  const changes: PlaceRegionEditorChanges = {}
  if (value.name !== initial?.name) changes.name = value.name
  if (value.kind !== initial?.kind) changes.kind = value.kind
  if (JSON.stringify(value.geometry) !== JSON.stringify(initial?.geometry)) changes.geometry = value.geometry
  if (value.visibility !== initial?.visibility) changes.visibility = value.visibility
  if (value.visibility === 'shared' && value.access_scope_id !== initial?.access_scope_id)
    changes.access_scope_id = value.access_scope_id
  return changes
}
