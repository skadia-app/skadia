import { useState, useEffect } from 'react'
import { keepPreviousData, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { SettingsSection } from '@/components/ui/SettingsSection'
import ConfirmModal from '@/components/ConfirmModal'
import { useToast } from '@/lib/toast'
import { AUTH_INPUT_CLASS } from '@/pages/auth/styles'
import { FALLBACK_LANGUAGE, isSupportedLanguage, LANGUAGE_OPTIONS, type SupportedLanguage } from '@/i18n/languages'
import {
  getEmailTemplates,
  previewEmailTemplate,
  resetEmailTemplate,
  saveEmailTemplate,
  sendEmailTemplateTest,
  type EmailTemplate,
  type RenderedEmailTemplate,
} from '@/api/adminSettings'
import { LabeledInput, RESET_LINK_CLASS, SAVE_BTN_CLASS, SECONDARY_BTN_CLASS } from './controls'

function translateKnownTemplate(t: ReturnType<typeof useTranslation>['t'], key: string): string {
  const translationKey = `settings.adminSystem.emailTemplates.labels.${key}`
  const translated = t(translationKey)
  if (translated !== translationKey) return translated
  return t('settings.adminSystem.emailTemplates.labels.unknown')
}

interface EmailTemplatesSectionProps {
  smtpConfigured: boolean
}

function languageLabel(code: SupportedLanguage): string {
  return LANGUAGE_OPTIONS.find(option => option.code === code)?.nativeLabel ?? code
}

export function EmailTemplatesSection({ smtpConfigured }: EmailTemplatesSectionProps) {
  const { t, i18n } = useTranslation()
  const queryClient = useQueryClient()
  const { addToast } = useToast()
  // Templates are edited per language; start with the admin's interface language.
  const [locale, setLocale] = useState<SupportedLanguage>(() => {
    const uiLanguage = i18n.resolvedLanguage ?? i18n.language
    return uiLanguage && isSupportedLanguage(uiLanguage) ? uiLanguage : FALLBACK_LANGUAGE
  })
  const {
    data: templates = [],
    isLoading,
    isPlaceholderData,
  } = useQuery({
    queryKey: ['admin-email-templates', locale],
    queryFn: () => getEmailTemplates(locale),
    staleTime: 60_000,
    // Keep the editor on screen while another language loads.
    placeholderData: keepPreviousData,
  })
  const [selectedKey, setSelectedKey] = useState('')
  const [subject, setSubject] = useState('')
  const [html, setHtml] = useState('')
  const [text, setText] = useState('')
  const [preview, setPreview] = useState<RenderedEmailTemplate | null>(null)
  const [busy, setBusy] = useState(false)
  // A language or template switch that waits for the admin to discard edits.
  const [pendingSwitch, setPendingSwitch] = useState<
    { kind: 'locale'; locale: SupportedLanguage } | { kind: 'template'; key: string } | null
  >(null)

  const selected = templates.find(t => t.key === selectedKey) ?? templates[0]
  // While another language loads, the fields still hold the previous language;
  // saving or testing them would target the wrong language.
  const locked = busy || isPlaceholderData
  const dirty =
    selected !== undefined && (subject !== selected.subject || html !== selected.html || text !== selected.text)

  function applySwitch(next: NonNullable<typeof pendingSwitch>) {
    if (next.kind === 'locale') setLocale(next.locale)
    else setSelectedKey(next.key)
  }

  function requestSwitch(next: NonNullable<typeof pendingSwitch>) {
    if (next.kind === 'locale' ? next.locale === locale : next.key === selected?.key) return
    if (dirty) setPendingSwitch(next)
    else applySwitch(next)
  }

  useEffect(() => {
    if (!selectedKey && templates.length > 0) setSelectedKey(templates[0].key)
  }, [selectedKey, templates])

  useEffect(() => {
    if (!selected) return
    setSubject(selected.subject)
    setHtml(selected.html)
    setText(selected.text)
    setPreview(null)
  }, [selected])

  async function handleSave() {
    if (!selected) return
    setBusy(true)
    try {
      await saveEmailTemplate(selected.key, locale, { subject, html, text, enabled: true })
      await queryClient.invalidateQueries({ queryKey: ['admin-email-templates'] })
      addToast({ type: 'success', title: t('settings.adminSystem.emailTemplates.toasts.saved') })
    } catch (err) {
      addToast({
        type: 'error',
        title: t('settings.adminSystem.toasts.saveFailed'),
        message: err instanceof Error ? err.message : undefined,
        duration: 0,
      })
    } finally {
      setBusy(false)
    }
  }

  async function handlePreview() {
    if (!selected) return
    setBusy(true)
    try {
      const rendered = await previewEmailTemplate(selected.key, locale, { subject, html, text, enabled: true })
      setPreview(rendered)
    } catch (err) {
      addToast({
        type: 'error',
        title: t('settings.adminSystem.emailTemplates.toasts.previewFailed'),
        message: err instanceof Error ? err.message : undefined,
        duration: 0,
      })
    } finally {
      setBusy(false)
    }
  }

  async function handleTest() {
    if (!selected) return
    setBusy(true)
    try {
      await sendEmailTemplateTest(selected.key, locale)
      addToast({ type: 'success', title: t('settings.adminSystem.smtp.testSent') })
    } catch (err) {
      addToast({
        type: 'error',
        title: t('settings.adminSystem.smtp.testFailed'),
        message: err instanceof Error ? err.message : undefined,
        duration: 0,
      })
    } finally {
      setBusy(false)
    }
  }

  async function handleReset() {
    if (!selected) return
    setBusy(true)
    try {
      await resetEmailTemplate(selected.key, locale)
      await queryClient.invalidateQueries({ queryKey: ['admin-email-templates'] })
      addToast({ type: 'success', title: t('settings.adminSystem.emailTemplates.toasts.defaultRestored') })
    } catch (err) {
      addToast({
        type: 'error',
        title: t('settings.adminSystem.emailTemplates.toasts.resetFailed'),
        message: err instanceof Error ? err.message : undefined,
        duration: 0,
      })
    } finally {
      setBusy(false)
    }
  }

  function handleHtmlChange(e: React.ChangeEvent<HTMLTextAreaElement>) {
    setHtml(e.currentTarget.value)
  }

  function handleTextChange(e: React.ChangeEvent<HTMLTextAreaElement>) {
    setText(e.currentTarget.value)
  }

  return (
    <SettingsSection
      title={t('settings.adminSystem.emailTemplates.title')}
      description={t('settings.adminSystem.emailTemplates.description')}
    >
      {isLoading || !selected ? (
        <div className="py-8 text-sm text-neutral-500">{t('settings.adminSystem.emailTemplates.loading')}</div>
      ) : (
        <div className="grid grid-cols-1 lg:grid-cols-[220px_1fr] gap-5">
          <div className="space-y-2">
            {templates.map((template: EmailTemplate) => (
              <button
                key={template.key}
                type="button"
                onClick={() => requestSwitch({ kind: 'template', key: template.key })}
                className={`w-full text-left px-3 py-2 rounded border text-sm transition-colors ${
                  selected.key === template.key
                    ? 'border-accent-400 bg-accent-50 text-accent-700 dark:bg-accent-900/20 dark:border-accent-600 dark:text-accent-300'
                    : 'border-neutral-200 dark:border-neutral-700 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800'
                }`}
              >
                <span className="block font-medium">{translateKnownTemplate(t, template.key)}</span>
                <span className="text-xs text-neutral-500">
                  {(template.override_locales ?? []).length > 0
                    ? t('settings.adminSystem.emailTemplates.customizedLanguages', {
                        languages: (template.override_locales ?? []).map(languageLabel).join(', '),
                      })
                    : t('settings.adminSystem.emailTemplates.standard')}
                </span>
              </button>
            ))}
          </div>

          <div className="space-y-4">
            <div className="space-y-2">
              <p className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
                {t('settings.adminSystem.emailTemplates.language')}
              </p>
              <div className="flex flex-wrap gap-2">
                {LANGUAGE_OPTIONS.map(option => {
                  const active = option.code === locale
                  const customized = (selected.override_locales ?? []).includes(option.code)
                  const status = customized
                    ? t('settings.adminSystem.emailTemplates.customized')
                    : t('settings.adminSystem.emailTemplates.standard')
                  return (
                    <button
                      key={option.code}
                      type="button"
                      aria-pressed={active}
                      title={status}
                      disabled={locked}
                      onClick={() => requestSwitch({ kind: 'locale', locale: option.code })}
                      className={`inline-flex items-center gap-1.5 px-3 py-1.5 rounded border text-sm transition-colors cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed ${
                        active
                          ? 'border-accent-400 bg-accent-50 text-accent-700 dark:bg-accent-900/20 dark:border-accent-600 dark:text-accent-300'
                          : 'border-neutral-200 dark:border-neutral-700 text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800'
                      }`}
                    >
                      <span lang={option.code}>{option.nativeLabel}</span>
                      <span
                        aria-hidden="true"
                        className={`h-2 w-2 rounded-full ${customized ? 'bg-accent-500' : 'bg-transparent'}`}
                      />
                      <span className="sr-only">{status}</span>
                    </button>
                  )
                })}
              </div>
              <p className="text-xs text-neutral-500">
                {selected.source === 'db'
                  ? t('settings.adminSystem.emailTemplates.languageCustomized', { language: languageLabel(locale) })
                  : t('settings.adminSystem.emailTemplates.languageStandard', { language: languageLabel(locale) })}
              </p>
              <p className="text-xs text-neutral-500">{t('settings.adminSystem.emailTemplates.languageHint')}</p>
            </div>
            <LabeledInput
              label={t('settings.adminSystem.emailTemplates.subject')}
              value={subject}
              onChange={setSubject}
              fieldKey="email.subject"
            />
            <div className="space-y-1">
              <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300">HTML</label>
              <textarea
                value={html}
                onChange={handleHtmlChange}
                rows={8}
                className={`${AUTH_INPUT_CLASS} font-mono text-xs min-h-48`}
              />
            </div>
            <div className="space-y-1">
              <label className="text-sm font-medium text-neutral-700 dark:text-neutral-300">Text</label>
              <textarea
                value={text}
                onChange={handleTextChange}
                rows={6}
                className={`${AUTH_INPUT_CLASS} font-mono text-xs min-h-36`}
              />
            </div>
            <div className="flex flex-wrap items-center gap-2">
              <button type="button" onClick={handleSave} disabled={locked} className={SAVE_BTN_CLASS}>
                {t('common.save')}
              </button>
              <button type="button" onClick={handlePreview} disabled={locked} className={SECONDARY_BTN_CLASS}>
                {t('settings.adminSystem.emailTemplates.preview')}
              </button>
              <button
                type="button"
                onClick={handleTest}
                disabled={locked || !smtpConfigured}
                className={SECONDARY_BTN_CLASS}
              >
                {t('settings.adminSystem.emailTemplates.sendTest')}
              </button>
              <button
                type="button"
                onClick={handleReset}
                disabled={locked || selected.source !== 'db'}
                className={RESET_LINK_CLASS}
              >
                {t('settings.adminSystem.actions.reset')}
              </button>
            </div>
            {preview && (
              <div className="space-y-2 border-t border-neutral-200 dark:border-neutral-800 pt-4">
                <div className="text-sm font-medium text-neutral-800 dark:text-neutral-200">{preview.subject}</div>
                <pre className="whitespace-pre-wrap rounded bg-neutral-100 dark:bg-neutral-900 p-3 text-xs text-neutral-700 dark:text-neutral-300 overflow-auto">
                  {preview.text}
                </pre>
              </div>
            )}
          </div>
        </div>
      )}
      {pendingSwitch && (
        <ConfirmModal
          title={t('settings.adminSystem.emailTemplates.discardTitle')}
          message={t('settings.adminSystem.emailTemplates.discardMessage')}
          confirmLabel={t('settings.adminSystem.emailTemplates.discard')}
          onConfirm={() => {
            applySwitch(pendingSwitch)
            setPendingSwitch(null)
          }}
          onClose={() => setPendingSwitch(null)}
        />
      )}
    </SettingsSection>
  )
}
