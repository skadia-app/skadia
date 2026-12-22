// Admin section for managing system map_layers (CRUD + bulk sort via up/down buttons).
import { useState, useCallback } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import type { TFunction } from 'i18next'
import { useToast } from '@/lib/toast'
import { useAdminMapLayers } from '@/hooks/useMapLayers'
import { useCapabilities } from '@/hooks/useCapabilities'
import {
  createMapLayer,
  patchMapLayer,
  deleteMapLayer,
  bulkSortMapLayers,
  type MapLayer,
  type MapLayerRole,
  type MapLayerSourceKind,
} from '@/api/mapLayers'
import { ModalShell } from '@/components/ui/ModalShell'
import ConfirmModal from '@/components/ConfirmModal'
import { ApiError } from '@/api/client'
import { featureAvailable } from '@/lib/deploymentCapabilities'
import MapAddressField from '@/components/MapAddressField'
import MapTemplateField from '@/components/MapTemplateField'
import MapTileFields from '@/components/MapTileFields'
import { AREA_FIELDS } from '@/lib/mapLayerArea'
import MapZoomFields from '@/components/MapZoomFields'
import { layerNeedsHttpsAddress } from '@/lib/mapLayerAddress'
import {
  addressMissing,
  changedValues,
  emptyLayerForm,
  formArea,
  layerConflictText,
  layerFormValues,
  newLayerFormValues,
  layerSaveErrorText,
  layerToForm,
  type MapLayerForm,
  zoomLimitsInvalid,
} from '@/lib/mapLayerForm'
import { layerTileTemplate } from '@/lib/mapLayerSource'
import { changedTileTemplateError } from '@/lib/tileTemplate'

function mapLayerLabels(t: TFunction) {
  return {
    title: t('mapLayersAdmin.title'),
    description: t('mapLayersAdmin.description'),
    addButton: t('mapLayersAdmin.addButton'),
    editButton: t('mapLayersAdmin.editButton'),
    deleteButton: t('mapLayersAdmin.deleteButton'),
    upButton: t('mapLayersAdmin.upButton'),
    downButton: t('mapLayersAdmin.downButton'),
    systemBadge: t('mapLayersAdmin.systemBadge'),
    disabledBadge: t('mapLayersAdmin.disabledBadge'),
    httpsBadge: t('mapLayersAdmin.httpsBadge'),
    httpsBadgeTitle: t('mapLayersAdmin.httpsBadgeTitle'),
    capWarning: t('mapLayersAdmin.capWarning'),
    modalAddTitle: t('mapLayersAdmin.modalAddTitle'),
    modalEditTitle: t('mapLayersAdmin.modalEditTitle'),
    modalSave: t('mapLayersAdmin.modalSave'),
    modalSaving: t('mapLayersAdmin.modalSaving'),
    modalCancel: t('common.cancel'),
    deleteConfirmTitle: t('mapLayersAdmin.deleteConfirmTitle'),
    deleteConfirmMsg: (name: string) => t('mapLayersAdmin.deleteConfirmMsg', { name }),
    deleteConfirmLabel: t('mapLayersAdmin.deleteConfirmLabel'),
    toastCreated: t('mapLayersAdmin.toasts.created'),
    toastUpdated: t('mapLayersAdmin.toasts.updated'),
    toastDeleted: t('mapLayersAdmin.toasts.deleted'),
    toastSortSaved: t('mapLayersAdmin.toasts.sortSaved'),
    toastError: t('common.viewLoadError'),
    conflict: (err: unknown) => layerConflictText(err, t),
    toastPrivateAddress: t('mapLayersAdmin.toasts.privateAddress'),
    saveError: (code: string) => layerSaveErrorText(code, t),
    fieldName: t('mapLayersAdmin.fields.name'),
    fieldRole: t('mapLayersAdmin.fields.role'),
    fieldRoleBase: t('mapLayersAdmin.fields.roleBase'),
    fieldRoleOverlay: t('mapLayersAdmin.fields.roleOverlay'),
    fieldSourceKind: t('mapLayersAdmin.fields.sourceKind'),
    sourceKindRasterTiles: t('mapLayersAdmin.sourceKinds.rasterTiles'),
    sourceKindVectorStyle: t('mapLayersAdmin.sourceKinds.vectorStyle'),
    sourceKindProtomapsOffline: t('mapLayersAdmin.sourceKinds.protomapsOffline'),
    fieldUrlTemplate: t('mapLayersAdmin.fields.urlTemplate'),
    fieldStyleUrl: t('mapLayersAdmin.fields.styleUrl'),
    fieldUrlEmptyHint: t('components.userCustomLayers.validation.urlRequired'),
    fieldAttribution: t('mapLayersAdmin.fields.attribution'),
    fieldDefaultOpacity: t('mapLayersAdmin.fields.defaultOpacity'),
    fieldEnabled: t('mapLayersAdmin.fields.enabled'),
    fieldRequiresCap: t('mapLayersAdmin.fields.requiresCapability'),
    fieldCapNone: t('mapLayersAdmin.fields.capabilityNone'),
    fixedAfterCreate: t('mapLayersAdmin.fields.fixedAfterCreate'),
    fixedShipped: t('mapLayersAdmin.fields.fixedShipped'),
    fieldProxy: t('mapLayers.proxy.label'),
    fieldProxyHint: t('mapLayers.proxy.hint', { variable: 'MAP_PROXY_ALLOWED_ENDPOINTS' }),
    fieldLabelsPeaks: t('mapLayers.labelsPeaks.label'),
    fieldLabelsPeaksHint: t('mapLayers.labelsPeaks.hint'),
    loading: t('mapLayersAdmin.loading'),
    systemDeleteDisabled: t('mapLayersAdmin.systemDeleteDisabled'),
    requiresCapabilityTitle: (capability: string | null | undefined) =>
      t('mapLayersAdmin.requiresCapabilityTitle', { capability: capability ?? '' }),
  }
}

type MapLayerLabels = ReturnType<typeof mapLayerLabels>

// ── Layer form state ──────────────────────────────────────────────────────────

interface AdminLayerForm extends MapLayerForm {
  enabled: boolean
  proxy_through_backend: boolean
  requires_capability: string // empty = none
}

const emptyForm = (): AdminLayerForm => ({
  ...emptyLayerForm('base'),
  enabled: true,
  proxy_through_backend: false,
  requires_capability: '',
})

const adminLayerToForm = (layer: MapLayer): AdminLayerForm => ({
  ...layerToForm(layer),
  enabled: layer.enabled,
  proxy_through_backend: layer.proxy_through_backend,
  requires_capability: layer.requires_capability ?? '',
})

const formToBody = (form: AdminLayerForm, storedLayer?: MapLayer) => ({
  ...(storedLayer ? layerFormValues(form, storedLayer.url_template) : newLayerFormValues(form)),
  enabled: form.enabled,
  // Only raster tiles can be loaded through the server.
  proxy_through_backend: form.source_kind === 'raster_tiles' && form.proxy_through_backend,
  requires_capability: form.requires_capability || null,
})

/** What the form changes. source_kind and role of a stored layer cannot be changed. */
function formChanges(form: AdminLayerForm, layer: MapLayer) {
  const {
    role: _role,
    source_kind: _kind,
    ...changes
  } = changedValues(formToBody(form, layer), formToBody(adminLayerToForm(layer), layer))
  // A style owns these fields, even after a temporary source selection.
  if (layer.source_kind === 'vector_style' && form.source_kind === 'vector_style') {
    delete changes.attribution
    delete changes.min_zoom
    delete changes.max_zoom
  }
  // System tile size and area are supplied by the catalog, not this form.
  if (layer.is_system) {
    delete changes.tile_size
    for (const field of AREA_FIELDS) delete changes[field]
  }
  return changes
}

/** Where tiles that the server loads can be tested, null while the form is not what it has stored. */
function proxiedTiles(form: AdminLayerForm, layer: MapLayer | null): string | null {
  if (!layer?.proxy_through_backend || !layer.enabled || Object.keys(formChanges(form, layer)).length > 0) return null
  return layerTileTemplate(layer) ?? null
}

// ── Layer modal ───────────────────────────────────────────────────────────────

interface LayerModalProps {
  layer: MapLayer | null // null = create mode
  capabilityKeys: string[]
  labels: MapLayerLabels
  onClose: () => void
  onSaved: () => void
}

function LayerModal({ layer, capabilityKeys, labels, onClose, onSaved }: LayerModalProps) {
  const { addToast } = useToast()
  const qc = useQueryClient()
  const [form, setForm] = useState<AdminLayerForm>(() => (layer ? adminLayerToForm(layer) : emptyForm()))

  function patch(update: Partial<AdminLayerForm>) {
    setForm(prev => ({ ...prev, ...update }))
  }

  const saveMut = useMutation({
    mutationFn: async () => {
      if (layer) {
        const changes = formChanges(form, layer)
        // Another server or another way to it requires the If-Match header.
        const sourceChanged = 'url_template' in changes || 'style_url' in changes || 'proxy_through_backend' in changes

        // Only send the request when there is actually something to change.
        // An empty PATCH body would either 200 no-op or 400 depending on backend.
        if (Object.keys(changes).length > 0) {
          await patchMapLayer(layer.id, changes, sourceChanged ? layer.updated_at : undefined)
        }
      } else {
        await createMapLayer(formToBody(form))
      }
    },
    onSuccess: () => {
      addToast({ type: 'success', title: layer ? labels.toastUpdated : labels.toastCreated })
      qc.invalidateQueries({ queryKey: ['map-layers'] })
      qc.invalidateQueries({ queryKey: ['admin-map-layers'] })
      onSaved()
      onClose()
    },
    onError: (err: unknown) => {
      if (err instanceof ApiError) {
        // Use structured JSON body for precise discrimination
        const code = typeof err.json?.error === 'string' ? err.json.error : ''
        const conflict = layer && labels.conflict(err)
        if (conflict) {
          addToast({ type: 'error', title: conflict, duration: 0 })
          qc.invalidateQueries({ queryKey: ['map-layers'] })
          qc.invalidateQueries({ queryKey: ['admin-map-layers'] })
          onClose()
          return
        }
        if (code === 'private_address_blocked') {
          // The browser never loads from the home network, but Skadia may.
          const viaSkadia = form.source_kind === 'raster_tiles' && !form.proxy_through_backend
          const title = (viaSkadia && labels.saveError('proxy_required')) || labels.toastPrivateAddress
          addToast({ type: 'error', title, duration: 0 })
          return
        }
        const saveError = labels.saveError(code)
        if (saveError) {
          addToast({ type: 'error', title: saveError, duration: 0 })
          return
        }
        addToast({ type: 'error', title: labels.toastError, message: err.body, duration: 0 })
        return
      }
      // Fallback: string-match for non-ApiError throws (network errors etc.)
      const msg = err instanceof Error ? err.message : String(err)
      addToast({ type: 'error', title: labels.toastError, message: msg, duration: 0 })
    },
  })

  const isRaster = form.source_kind === 'raster_tiles'
  const isVectorStyle = form.source_kind === 'vector_style'
  const shipped = layer?.is_system ?? false
  const zoomInvalid = !isVectorStyle && zoomLimitsInvalid(form, layer)
  const addressInvalid = addressMissing(form) || (isRaster && changedTileTemplateError(form, layer) !== null)
  // Explains why fields of a shipped layer are disabled.
  const fixedHint = shipped ? 'layer-modal-fixed' : undefined

  return (
    <ModalShell onClose={onClose} maxWidth="max-w-lg" className="max-h-[90dvh] overflow-y-auto">
      <div className="p-5 space-y-4">
        <h2 className="text-base font-semibold text-neutral-900 dark:text-neutral-100">
          {layer ? labels.modalEditTitle : labels.modalAddTitle}
        </h2>

        {layer === null && <MapTemplateField id="layer-modal-template" form={form} onChange={patch} />}

        {/* Name */}
        <div className="space-y-1">
          <label
            htmlFor="layer-modal-name"
            className="block text-sm font-medium text-neutral-700 dark:text-neutral-300"
          >
            {labels.fieldName}
          </label>
          <input
            id="layer-modal-name"
            type="text"
            value={form.name}
            onChange={e => patch({ name: e.target.value })}
            className="w-full rounded-md border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100 px-3 py-1.5 text-sm focus:outline-none focus:ring-1 focus:ring-accent-DEFAULT"
          />
        </div>

        {/* Role */}
        <fieldset
          className="space-y-1 disabled:opacity-50"
          disabled={layer !== null}
          aria-describedby={layer ? 'layer-modal-fixed' : undefined}
        >
          <legend className="text-sm font-medium text-neutral-700 dark:text-neutral-300">{labels.fieldRole}</legend>
          <div className="flex gap-4">
            {(['base', 'overlay'] as MapLayerRole[]).map(r => (
              <label key={r} className="flex items-center gap-2 cursor-pointer">
                <input
                  type="radio"
                  name="role"
                  value={r}
                  checked={form.role === r}
                  onChange={() => patch({ role: r })}
                  className="accent-accent-DEFAULT"
                />
                <span className="text-sm text-neutral-700 dark:text-neutral-300">
                  {r === 'base' ? labels.fieldRoleBase : labels.fieldRoleOverlay}
                </span>
              </label>
            ))}
          </div>
        </fieldset>

        {/* Source kind */}
        <div className="space-y-1">
          <label
            htmlFor="layer-modal-source-kind"
            className="block text-sm font-medium text-neutral-700 dark:text-neutral-300"
          >
            {labels.fieldSourceKind}
          </label>
          <select
            id="layer-modal-source-kind"
            disabled={layer !== null}
            aria-describedby={layer ? 'layer-modal-fixed' : undefined}
            value={form.source_kind}
            onChange={e => patch({ source_kind: e.target.value as MapLayerSourceKind })}
            className="w-full rounded-md border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100 px-3 py-1.5 text-sm focus:outline-none focus:ring-1 focus:ring-accent-DEFAULT disabled:opacity-50"
          >
            <option value="raster_tiles">{labels.sourceKindRasterTiles}</option>
            <option value="vector_style">{labels.sourceKindVectorStyle}</option>
            <option value="protomaps_offline">{labels.sourceKindProtomapsOffline}</option>
          </select>
          {layer && (
            <p id="layer-modal-fixed" className="text-xs text-neutral-500 dark:text-neutral-400">
              {shipped ? labels.fixedShipped : labels.fixedAfterCreate}
            </p>
          )}
        </div>

        {/* URL — conditional on source_kind */}
        {isRaster && (
          <MapAddressField
            id="layer-modal-url-template"
            label={labels.fieldUrlTemplate}
            form={form}
            stored={layer}
            proxiedTiles={proxiedTiles(form, layer)}
            fixedHint={fixedHint}
            onChange={patch}
          />
        )}
        {isRaster && (
          <div className="space-y-1">
            <label className="flex items-center gap-2 cursor-pointer has-disabled:cursor-default has-disabled:opacity-50">
              <input
                type="checkbox"
                checked={form.proxy_through_backend}
                onChange={e => patch({ proxy_through_backend: e.target.checked })}
                disabled={shipped}
                aria-describedby={fixedHint ?? 'layer-modal-proxy-hint'}
                className="h-4 w-4 rounded border-neutral-300 accent-accent-DEFAULT"
              />
              <span className="text-sm text-neutral-700 dark:text-neutral-300">{labels.fieldProxy}</span>
            </label>
            {!shipped && (
              <p id="layer-modal-proxy-hint" className="text-xs text-neutral-500 dark:text-neutral-400">
                {labels.fieldProxyHint}
              </p>
            )}
          </div>
        )}
        {isVectorStyle && (
          <div className="space-y-1">
            <label
              htmlFor="layer-modal-style-url"
              className="block text-sm font-medium text-neutral-700 dark:text-neutral-300"
            >
              {labels.fieldStyleUrl}
            </label>
            <input
              id="layer-modal-style-url"
              disabled={shipped}
              aria-describedby={fixedHint ?? 'layer-modal-style-url-empty'}
              type="url"
              required
              aria-invalid={addressMissing(form)}
              value={form.style_url}
              onChange={e => patch({ style_url: e.target.value })}
              placeholder="https://example.com/style.json"
              className="w-full rounded-md border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100 px-3 py-1.5 text-sm focus:outline-none focus:ring-1 focus:ring-accent-DEFAULT disabled:opacity-50"
            />
            <p id="layer-modal-style-url-empty" role="status" className="text-xs text-red-500 dark:text-red-400">
              {addressMissing(form) && labels.fieldUrlEmptyHint}
            </p>
          </div>
        )}

        {/* A vector style supplies its own attribution and zoom range. */}
        {!isVectorStyle && (
          <>
            <div className="space-y-1">
              <label
                htmlFor="layer-modal-attribution"
                className="block text-sm font-medium text-neutral-700 dark:text-neutral-300"
              >
                {labels.fieldAttribution}
              </label>
              <textarea
                id="layer-modal-attribution"
                value={form.attribution}
                onChange={e => patch({ attribution: e.target.value })}
                rows={2}
                className="w-full rounded-md border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100 px-3 py-1.5 text-sm focus:outline-none focus:ring-1 focus:ring-accent-DEFAULT resize-none"
              />
            </div>

            <MapZoomFields id="layer-modal" form={form} invalid={zoomInvalid} onChange={patch} />
          </>
        )}

        {isRaster && !shipped && <MapTileFields id="layer-modal" form={form} onChange={patch} />}

        {/* Default opacity */}
        <div className="space-y-1">
          <label className="flex items-center justify-between text-sm font-medium text-neutral-700 dark:text-neutral-300">
            <span>{labels.fieldDefaultOpacity}</span>
            <span className="tabular-nums text-neutral-500">{form.default_opacity_pct}%</span>
          </label>
          <input
            type="range"
            min={0}
            max={100}
            value={form.default_opacity_pct}
            onChange={e => patch({ default_opacity_pct: e.target.value })}
            className="w-full accent-accent-DEFAULT"
          />
        </div>

        {/* Requires capability */}
        <div className="space-y-1">
          <label htmlFor="layer-modal-cap" className="block text-sm font-medium text-neutral-700 dark:text-neutral-300">
            {labels.fieldRequiresCap}
          </label>
          <select
            id="layer-modal-cap"
            disabled={shipped}
            aria-describedby={fixedHint}
            value={form.requires_capability}
            onChange={e => patch({ requires_capability: e.target.value })}
            className="w-full rounded-md border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100 px-3 py-1.5 text-sm focus:outline-none focus:ring-1 focus:ring-accent-DEFAULT disabled:opacity-50"
          >
            <option value="">{labels.fieldCapNone}</option>
            {capabilityKeys.map(k => (
              <option key={k} value={k}>
                {k}
              </option>
            ))}
          </select>
        </div>

        {/* Base map writes its own summit names (not evaluated for the offline map) */}
        {form.role === 'base' && form.source_kind !== 'protomaps_offline' && (
          <div className="space-y-1">
            <label className="flex items-center gap-2 cursor-pointer">
              <input
                type="checkbox"
                checked={form.labels_peaks}
                onChange={e => patch({ labels_peaks: e.target.checked })}
                aria-describedby="layer-modal-labels-peaks-hint"
                className="h-4 w-4 rounded border-neutral-300 accent-accent-DEFAULT"
              />
              <span className="text-sm text-neutral-700 dark:text-neutral-300">{labels.fieldLabelsPeaks}</span>
            </label>
            <p id="layer-modal-labels-peaks-hint" className="text-xs text-neutral-400 dark:text-neutral-500">
              {labels.fieldLabelsPeaksHint}
            </p>
          </div>
        )}

        {/* Enabled */}
        <label className="flex items-center gap-2 cursor-pointer">
          <input
            type="checkbox"
            checked={form.enabled}
            onChange={e => patch({ enabled: e.target.checked })}
            className="h-4 w-4 rounded border-neutral-300 accent-accent-DEFAULT"
          />
          <span className="text-sm text-neutral-700 dark:text-neutral-300">{labels.fieldEnabled}</span>
        </label>

        {/* Actions */}
        <div className="flex gap-2 pt-2 border-t border-neutral-200 dark:border-neutral-700">
          <button
            type="button"
            onClick={() => saveMut.mutate()}
            disabled={
              saveMut.isPending || !form.name.trim() || addressInvalid || zoomInvalid || formArea(form).problem !== null
            }
            className="cursor-pointer rounded-lg px-4 py-2 text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed transition-colors"
          >
            {saveMut.isPending ? labels.modalSaving : labels.modalSave}
          </button>
          <button
            type="button"
            onClick={onClose}
            disabled={saveMut.isPending}
            className="cursor-pointer rounded-lg border border-neutral-300 dark:border-neutral-600 px-4 py-2 text-sm text-neutral-600 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800 disabled:opacity-50 disabled:cursor-not-allowed transition-colors"
          >
            {labels.modalCancel}
          </button>
        </div>
      </div>
    </ModalShell>
  )
}

// ── Main component ────────────────────────────────────────────────────────────

export function MapLayersAdminSection() {
  const { t } = useTranslation()
  const labels = mapLayerLabels(t)
  const { addToast } = useToast()
  const qc = useQueryClient()
  const { raw: layers, isLoading } = useAdminMapLayers()
  const { data: caps } = useCapabilities()

  const [showModal, setShowModal] = useState(false)
  const [modalLayer, setModalLayer] = useState<MapLayer | null>(null)
  const [deleteTarget, setDeleteTarget] = useState<MapLayer | null>(null)

  // Sorted copy for display
  const sorted = [...layers].sort((a, b) => a.sort_order - b.sort_order)

  const capabilityKeys = caps
    ? Array.from(
        new Set([...Object.keys(caps.features ?? {}), ...Object.keys(caps).filter(k => typeof caps[k] === 'boolean')]),
      ).sort()
    : []

  const deleteMut = useMutation({
    mutationFn: (id: number) => deleteMapLayer(id),
    onSuccess: () => {
      addToast({ type: 'success', title: labels.toastDeleted })
      qc.invalidateQueries({ queryKey: ['map-layers'] })
      qc.invalidateQueries({ queryKey: ['admin-map-layers'] })
      setDeleteTarget(null)
    },
    onError: (err: unknown) => {
      const msg = err instanceof Error ? err.message : String(err)
      addToast({ type: 'error', title: labels.toastError, message: msg, duration: 0 })
      setDeleteTarget(null)
    },
  })

  const sortMut = useMutation({
    mutationFn: bulkSortMapLayers,
    onSuccess: () => {
      addToast({ type: 'success', title: labels.toastSortSaved })
      qc.invalidateQueries({ queryKey: ['map-layers'] })
      qc.invalidateQueries({ queryKey: ['admin-map-layers'] })
    },
    onError: (err: unknown) => {
      const msg = err instanceof Error ? err.message : String(err)
      addToast({ type: 'error', title: labels.toastError, message: msg, duration: 0 })
    },
  })

  const moveLayer = useCallback(
    (idx: number, direction: -1 | 1) => {
      const next = [...sorted]
      const swapIdx = idx + direction
      if (swapIdx < 0 || swapIdx >= next.length) return
      // Swap sort orders
      const aOrder = next[idx].sort_order
      const bOrder = next[swapIdx].sort_order
      next[idx] = { ...next[idx], sort_order: bOrder }
      next[swapIdx] = { ...next[swapIdx], sort_order: aOrder }
      sortMut.mutate([
        { id: next[idx].id, sort_order: bOrder },
        { id: next[swapIdx].id, sort_order: aOrder },
      ])
    },
    [sorted, sortMut],
  )

  function capSatisfied(l: MapLayer): boolean {
    if (!l.requires_capability) return true
    if (!caps) return false
    return featureAvailable(caps, l.requires_capability)
  }

  if (isLoading) {
    return (
      <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 p-5">
        <p className="text-sm text-neutral-400">{labels.loading}</p>
      </div>
    )
  }

  return (
    <section className="rounded-xl border border-neutral-200 dark:border-neutral-800 p-5 space-y-4">
      {/* Header */}
      <div className="flex items-start justify-between gap-4">
        <div>
          <h3 className="text-sm font-medium text-neutral-900 dark:text-neutral-100">{labels.title}</h3>
          <p className="text-xs text-neutral-500 dark:text-neutral-400 mt-0.5">{labels.description}</p>
        </div>
        <button
          type="button"
          onClick={() => {
            setModalLayer(null)
            setShowModal(true)
          }}
          className="shrink-0 cursor-pointer rounded-lg px-3 py-1.5 text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 transition-colors"
        >
          {labels.addButton}
        </button>
      </div>

      {/* Layer list */}
      <ul className="space-y-2">
        {sorted.map((layer, idx) => {
          const satisfied = capSatisfied(layer)
          return (
            <li
              key={layer.id}
              className="flex items-center gap-2 rounded-lg border border-neutral-200 dark:border-neutral-700 px-3 py-2"
            >
              {/* Sort buttons */}
              <div className="flex flex-col gap-0.5 shrink-0">
                <button
                  type="button"
                  disabled={idx === 0 || sortMut.isPending}
                  onClick={() => moveLayer(idx, -1)}
                  aria-label={labels.upButton}
                  className="p-0.5 text-neutral-400 hover:text-neutral-700 dark:hover:text-neutral-200 disabled:opacity-30 disabled:cursor-not-allowed cursor-pointer"
                >
                  ▲
                </button>
                <button
                  type="button"
                  disabled={idx === sorted.length - 1 || sortMut.isPending}
                  onClick={() => moveLayer(idx, 1)}
                  aria-label={labels.downButton}
                  className="p-0.5 text-neutral-400 hover:text-neutral-700 dark:hover:text-neutral-200 disabled:opacity-30 disabled:cursor-not-allowed cursor-pointer"
                >
                  ▼
                </button>
              </div>

              {/* Layer info */}
              <div className="flex-1 min-w-0 space-y-0.5">
                <div className="flex items-center gap-2 flex-wrap">
                  <span className="text-sm font-medium text-neutral-900 dark:text-neutral-100 truncate">
                    {layer.name}
                  </span>
                  {layer.is_system && (
                    <span className="text-xs px-1.5 py-0.5 rounded bg-neutral-100 dark:bg-neutral-800 text-neutral-500">
                      {labels.systemBadge}
                    </span>
                  )}
                  {!layer.enabled && (
                    <span className="text-xs px-1.5 py-0.5 rounded bg-amber-100 dark:bg-amber-900/30 text-amber-700 dark:text-amber-400">
                      {labels.disabledBadge}
                    </span>
                  )}
                  {layerNeedsHttpsAddress(layer) && (
                    <span
                      className="text-xs px-1.5 py-0.5 rounded bg-amber-100 dark:bg-amber-900/30 text-amber-700 dark:text-amber-400"
                      title={labels.httpsBadgeTitle}
                    >
                      {labels.httpsBadge}
                      <span className="sr-only">: {labels.httpsBadgeTitle}</span>
                    </span>
                  )}
                  {!satisfied && (
                    <span
                      className="text-xs px-1.5 py-0.5 rounded bg-red-100 dark:bg-red-900/30 text-red-600 dark:text-red-400"
                      title={labels.requiresCapabilityTitle(layer.requires_capability)}
                    >
                      ⚠️ {labels.capWarning}
                    </span>
                  )}
                  {satisfied && layer.requires_capability && (
                    <span className="text-xs px-1.5 py-0.5 rounded bg-emerald-100 dark:bg-emerald-900/30 text-emerald-700 dark:text-emerald-400">
                      ✅ {layer.requires_capability}
                    </span>
                  )}
                </div>
                <p className="text-xs text-neutral-400 dark:text-neutral-500 truncate">
                  {layer.source_kind} · {layer.role} · {layer.url_template ?? layer.style_url ?? '—'}
                </p>
              </div>

              {/* Actions */}
              <div className="flex items-center gap-1 shrink-0">
                <button
                  type="button"
                  onClick={() => {
                    setModalLayer(layer)
                    setShowModal(true)
                  }}
                  className="cursor-pointer rounded px-2 py-1 text-xs font-medium text-neutral-600 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors"
                >
                  {labels.editButton}
                </button>
                <button
                  type="button"
                  disabled={layer.is_system}
                  onClick={() => setDeleteTarget(layer)}
                  title={layer.is_system ? labels.systemDeleteDisabled : undefined}
                  className="cursor-pointer rounded px-2 py-1 text-xs font-medium text-red-600 dark:text-red-400 hover:bg-red-50 dark:hover:bg-red-900/20 disabled:opacity-40 disabled:cursor-not-allowed transition-colors"
                >
                  {labels.deleteButton}
                </button>
              </div>
            </li>
          )
        })}
      </ul>

      {/* Edit / Create modal */}
      {showModal && (
        <LayerModal
          layer={modalLayer}
          capabilityKeys={capabilityKeys}
          labels={labels}
          onClose={() => setShowModal(false)}
          onSaved={() => setShowModal(false)}
        />
      )}

      {/* Delete confirm */}
      {deleteTarget && (
        <ConfirmModal
          title={labels.deleteConfirmTitle}
          message={labels.deleteConfirmMsg(deleteTarget.name)}
          confirmLabel={labels.deleteConfirmLabel}
          isPending={deleteMut.isPending}
          onConfirm={() => deleteMut.mutate(deleteTarget.id)}
          onClose={() => setDeleteTarget(null)}
        />
      )}
    </section>
  )
}
