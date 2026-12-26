import { useRef } from 'react'
import { useTranslation } from 'react-i18next'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { inputClass, currentLanguage } from './catalog'
import { templatePreview, unknownTemplateTokens } from './templatePreview'

const tokens = ['sport_label', 'weekday', 'distance', 'duration', 'gear_name', 'avg_temp', 'tss']

export function TemplateEditor({
  action,
  params,
  triggerEvent,
  onChange,
}: {
  action: string
  params: Record<string, unknown>
  triggerEvent: string
  onChange: (params: Record<string, unknown>) => void
}) {
  const { t, i18n } = useTranslation()
  const { options } = useUnitFormatters()
  const input = useRef<HTMLInputElement | HTMLTextAreaElement | null>(null)
  const text = typeof params.template === 'string' ? params.template : ''
  const description = action === 'set_description'
  const fragment = action === 'prepend_title' || action === 'append_title'
  const enriched = triggerEvent !== 'on_import'
  const available = [
    ...tokens,
    ...(fragment ? [] : ['title']),
    ...(enriched ? ['city', 'highest_summit', 'weather_condition'] : []),
  ]
  const sample = {
    title: t('ruleEditor.text.sampleTitle'),
    started_at: '2025-01-05T10:00:00Z',
    timezone: 'UTC',
    sport_type: 'cycling',
    distance_m: 23700,
    moving_time_s: 3900,
    elevation_gain_m: 240,
    gear_name: 'A1',
    avg_temperature_c: 14,
    tss: 52,
    ...(enriched ? { start_city: 'Lunora', highest_summit: 'Monte Alba', weather_condition: 'klar' } : {}),
  }
  const preview = templatePreview(text, sample, {
    locale: currentLanguage(i18n.language),
    units: options.units,
    multiline: description,
  })
  const unknown = unknownTemplateTokens(text)
  const limit = description ? 2000 : fragment ? 200 : undefined
  const label = description
    ? t('automationRules.summary.actions.set_description')
    : action === 'notify'
      ? t('ruleEditor.notification')
      : t('ruleEditor.actionParams.newTitle')
  function update(template: string) {
    onChange({ ...params, template })
  }
  function insert(name: string) {
    const start = input.current?.selectionStart ?? text.length
    const end = input.current?.selectionEnd ?? start
    const token = '{' + name + '}'
    const value = text.slice(0, start) + token + text.slice(end)
    update(value)
    requestAnimationFrame(() => {
      input.current?.focus()
      input.current?.setSelectionRange(start + token.length, start + token.length)
    })
  }
  const common = {
    'aria-label': label,
    placeholder: label,
    className: inputClass + ' w-full',
    value: text,
    autoComplete: 'off',
    ref: (el: HTMLInputElement | HTMLTextAreaElement | null) => {
      input.current = el
    },
  }
  return (
    <div className="min-w-0 flex-1 space-y-2">
      {description ? (
        <textarea {...common} rows={3} onChange={event => update(event.target.value)} />
      ) : (
        <input {...common} type="text" onChange={event => update(event.target.value)} />
      )}
      <div className="flex flex-wrap gap-1">
        {available.map(name => (
          <button
            type="button"
            key={name}
            onClick={() => insert(name)}
            className="rounded border border-neutral-300 px-2 py-1 text-xs text-neutral-700 hover:border-accent-DEFAULT dark:border-neutral-600 dark:text-neutral-200"
          >
            {'{' + name + '}'}
          </button>
        ))}
      </div>
      {text && (
        <div className="text-sm break-words whitespace-pre-wrap text-neutral-700 dark:text-neutral-200">
          <span className="font-medium">{t('ruleEditor.text.example')}</span>{' '}
          <output>{preview || t('ruleEditor.text.empty')}</output>
        </div>
      )}
      {unknown.length > 0 && (
        <p className="break-all text-xs text-amber-700 dark:text-amber-300">
          {t('ruleEditor.text.unknown', { tokens: unknown.join(', ') })}
        </p>
      )}
      {limit && Array.from(text).length > limit && (
        <p role="alert" className="text-xs text-rose-700 dark:text-rose-300">
          {t('ruleEditor.text.limit', { limit })}
        </p>
      )}
      {fragment && <p className="text-xs text-neutral-600 dark:text-neutral-300">{t('ruleEditor.text.stable')}</p>}
      {(fragment || description) && (
        <label className="flex items-center gap-2 text-sm">
          <input
            type="checkbox"
            checked={description ? params.only_if_empty !== false : params.overwrite_manual === true}
            onChange={e =>
              onChange({ ...params, [description ? 'only_if_empty' : 'overwrite_manual']: e.target.checked })
            }
          />
          {description ? t('ruleEditor.text.onlyEmpty') : t('ruleEditor.text.overwrite')}
        </label>
      )}
    </div>
  )
}
