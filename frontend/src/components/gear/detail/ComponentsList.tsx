import { useState, useEffect } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { createComponent, updateComponent, deleteComponent } from '@/api/gear'
import type { GearComponent, GearStatus } from '@/api/types'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { useGearSchema } from '@/lib/gearSchema'
import { componentTypeLabel } from '@/lib/gearSchemaHelpers'
import { weightText } from '@/lib/technicalUnits'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import ComponentForm, { type ComponentFormData } from './ComponentForm'
import { ComponentImagesSection } from './GearImages'
import ComponentHistoryPanel from './ComponentHistoryPanel'
import ServiceEventsPanel from './ServiceEventsPanel'
import TransferDialog from './TransferDialog'

export default function ComponentsList({
  gearId,
  gearType,
  currency,
  components,
  focusComponentId,
}: {
  gearId: string
  gearType: string
  currency?: string
  components: GearComponent[]
  focusComponentId?: string | null
}) {
  const { t, i18n } = useTranslation()
  const schema = useGearSchema()
  const language = supportedLanguageFrom(i18n.language)
  // Component types from the catalog carry a key; free-text types are shown as entered.
  const typeLabel = (comp: GearComponent) =>
    componentTypeLabel(schema, comp.type_key || comp.type, language) ?? comp.type
  const { options, formatDistanceCompact, formatElevationGain, formatElevationLoss } = useUnitFormatters()
  const queryClient = useQueryClient()
  const [adding, setAdding] = useState(false)
  const [editingId, setEditingId] = useState<string | null>(null)
  const [transferringId, setTransferringId] = useState<string | null>(null)
  const [historyId, setHistoryId] = useState<string | null>(null)
  const [serviceId, setServiceId] = useState<string | null>(null)
  const [expandedId, setExpandedId] = useState<string | null>(null)

  useEffect(() => {
    if (!focusComponentId) return
    if (!components.some(component => component.id === focusComponentId)) return
    setExpandedId(focusComponentId)
    setServiceId(focusComponentId)
    const frame = window.requestAnimationFrame(() => {
      document
        .querySelector(`[data-component-row="${cssEscapeIdentifier(focusComponentId)}"]`)
        ?.scrollIntoView({ block: 'center', behavior: 'smooth' })
    })
    return () => window.cancelAnimationFrame(frame)
  }, [components, focusComponentId])

  const addMutation = useMutation({
    mutationFn: (data: ComponentFormData) => createComponent(gearId, data),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['gear-detail', gearId] })
      setAdding(false)
    },
  })

  const editMutation = useMutation({
    mutationFn: ({ id, data }: { id: string; data: ComponentFormData }) => updateComponent(id, data),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['gear-detail', gearId] })
      setEditingId(null)
    },
  })

  const removeMutation = useMutation({
    mutationFn: (id: string) => deleteComponent(id),
    onSuccess: () => {
      // Components on other gear may have named the deleted one as their parent.
      queryClient.invalidateQueries({ queryKey: ['gear-detail'] })
    },
  })

  return (
    <div>
      <div className="flex items-center justify-between mb-3">
        <h2 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
          {t('gearPages.components.title')}
        </h2>
        <button
          onClick={() => setAdding(true)}
          className="px-3 py-1.5 rounded-lg text-sm font-medium text-accent-600 dark:text-orange-400 hover:bg-orange-50 dark:hover:bg-orange-900/20 transition-colors cursor-pointer"
        >
          {t('gearPages.actions.add')}
        </button>
      </div>

      {adding && (
        <div className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-4 mb-4">
          <ComponentForm
            gearType={gearType}
            currency={currency}
            onSave={data => addMutation.mutate(data)}
            onCancel={() => setAdding(false)}
            isSaving={addMutation.isPending}
          />
        </div>
      )}

      {components.length > 0 ? (
        <div className="space-y-2">
          {components.map(comp => (
            <div
              key={comp.id}
              data-component-row={comp.id}
              className="rounded-lg border border-neutral-200 dark:border-neutral-800 p-3 scroll-mt-24"
            >
              {editingId === comp.id ? (
                <ComponentForm
                  component={comp}
                  gearType={gearType}
                  currency={currency}
                  onSave={data => editMutation.mutate({ id: comp.id, data })}
                  onCancel={() => setEditingId(null)}
                  isSaving={editMutation.isPending}
                />
              ) : (
                <div>
                  <div className="flex items-center justify-between">
                    <button
                      className="cursor-pointer min-w-0 flex-1 text-left group"
                      onClick={() => setExpandedId(expandedId === comp.id ? null : comp.id)}
                    >
                      <div className="flex items-center gap-2">
                        <svg
                          className={`w-3.5 h-3.5 text-neutral-400 transition-transform flex-shrink-0 ${expandedId === comp.id ? 'rotate-90' : ''}`}
                          fill="none"
                          viewBox="0 0 24 24"
                          stroke="currentColor"
                          strokeWidth={2.5}
                        >
                          <path strokeLinecap="round" strokeLinejoin="round" d="M9 5l7 7-7 7" />
                        </svg>
                        <span className="text-sm font-medium text-neutral-900 dark:text-neutral-100 group-hover:text-accent-DEFAULT transition-colors">
                          {comp.name}
                        </span>
                        <ComponentStatusBadge status={comp.status} />
                      </div>
                      <div className="text-xs text-neutral-500 dark:text-neutral-400 mt-0.5 ml-5 flex flex-wrap gap-x-2 gap-y-0.5">
                        {[
                          typeLabel(comp),
                          [comp.brand, comp.model].filter(Boolean).join(' '),
                          comp.total_distance_m < 0 ? '' : formatDistanceCompact(comp.total_distance_m),
                          formatComponentDuration(comp.total_time_s),
                          comp.total_elevation_gain_m > 0 ? formatElevationGain(comp.total_elevation_gain_m) : '',
                          comp.total_elevation_loss_m > 0 ? formatElevationLoss(comp.total_elevation_loss_m) : '',
                          comp.weight_g != null ? weightText(comp.weight_g, options.units, i18n.language) : '',
                        ]
                          .filter(Boolean)
                          .map((part, index) => (
                            <span key={`${part}-${index}`}>{part}</span>
                          ))}
                        {/* A negative stored total is not taken over into the history: name it on the row. */}
                        {comp.total_distance_m < 0 && (
                          <span className="font-medium text-amber-800 dark:text-amber-200">
                            {t('gearPages.components.invalidTotal', {
                              value: formatDistanceCompact(comp.total_distance_m),
                            })}
                          </span>
                        )}
                      </div>
                    </button>
                    <div className="flex items-center gap-2 flex-shrink-0">
                      <button
                        onClick={() => setServiceId(serviceId === comp.id ? null : comp.id)}
                        className="text-xs text-neutral-500 hover:text-neutral-700 dark:hover:text-neutral-300 cursor-pointer"
                      >
                        {t('gearPages.service.title')}
                      </button>
                      <button
                        onClick={() => setHistoryId(historyId === comp.id ? null : comp.id)}
                        className="text-xs text-neutral-500 hover:text-neutral-700 dark:hover:text-neutral-300 cursor-pointer"
                      >
                        {t('gearPages.components.history')}
                      </button>
                      <button
                        onClick={() => setTransferringId(comp.id)}
                        className="text-xs text-blue-500 hover:text-blue-700 dark:text-blue-400 dark:hover:text-blue-300 cursor-pointer"
                      >
                        {t('gearPages.components.transfer')}
                      </button>
                      <button
                        onClick={() => setEditingId(comp.id)}
                        className="text-xs text-neutral-500 hover:text-neutral-700 dark:hover:text-neutral-300 cursor-pointer"
                      >
                        {t('gearPages.actions.edit')}
                      </button>
                      <button
                        onClick={() => removeMutation.mutate(comp.id)}
                        disabled={removeMutation.isPending}
                        className="text-xs text-rose-500 hover:text-rose-700 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
                      >
                        {t('gearPages.actions.remove')}
                      </button>
                    </div>
                  </div>

                  {expandedId === comp.id && (
                    <div className="mt-2 ml-5 space-y-1">
                      {comp.serial_number && (
                        <div className="text-xs text-neutral-400">
                          {t('gearPages.components.serialNumber')}: {comp.serial_number}
                        </div>
                      )}
                      <ComponentImagesSection componentId={comp.id} />
                    </div>
                  )}

                  {transferringId === comp.id && (
                    <TransferDialog
                      component={comp}
                      currentGearId={gearId}
                      currentGearType={gearType}
                      onClose={() => setTransferringId(null)}
                    />
                  )}

                  {historyId === comp.id && <ComponentHistoryPanel componentId={comp.id} />}

                  {serviceId === comp.id && (
                    <ServiceEventsPanel componentId={comp.id} status={comp.status} currency={currency} />
                  )}
                </div>
              )}
            </div>
          ))}
        </div>
      ) : (
        !adding && <p className="text-sm text-neutral-400 py-4 text-center">{t('gearPages.components.empty')}</p>
      )}
    </div>
  )
}

function ComponentStatusBadge({ status }: { status: GearStatus }) {
  const { t } = useTranslation()
  if (status === 'active') return null
  const styles: Record<string, string> = {
    stored: 'bg-amber-100 text-amber-600 dark:bg-amber-900/30 dark:text-amber-400',
    retired: 'bg-neutral-100 text-neutral-500 dark:bg-neutral-800 dark:text-neutral-400',
  }
  return (
    <span className={`px-1.5 py-0.5 rounded text-xs font-medium ${styles[status] ?? ''}`}>
      {status === 'stored' || status === 'retired' ? t(`gearPages.status.${status}`) : t('gearPages.status.unknown')}
    </span>
  )
}

function formatComponentDuration(seconds: number): string {
  const minutes = Math.round(Math.max(0, seconds) / 60)
  if (minutes < 60) return `${minutes} min`
  return `${Math.round(minutes / 60)} h`
}

function cssEscapeIdentifier(value: string): string {
  if (typeof CSS !== 'undefined' && typeof CSS.escape === 'function') {
    return CSS.escape(value)
  }
  return value.replace(/["\\]/g, '\\$&')
}
