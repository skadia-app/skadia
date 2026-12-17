import { apiFetch } from '@/lib/auth'
import type { SupportedLanguage } from '@/i18n/languages'

export interface SettingField {
  value: string
  source: 'env' | 'db' | 'default'
  locked?: boolean
  /** Environment variable that locks the field, when locked. */
  env_var?: string
  /** The stored value or environment override is invalid. Only environment overrides remain locked. */
  invalid?: boolean
  /** No stored snapshot or valid explicit environment value is available. */
  unavailable?: boolean
  has_value?: boolean
}

export interface SettingsResponseMeta {
  storage_backend?: string
  oauth_encryption_configured?: string
}

export type SettingsResponse = Record<string, Record<string, SettingField>> & {
  _meta?: SettingsResponseMeta
}

export interface EmailTemplate {
  key: string
  /** Language this template is sent in. */
  locale: SupportedLanguage
  subject: string
  html: string
  text: string
  enabled: boolean
  source: 'default' | 'db'
  updated_at?: string
  /** Languages that have a customized version of this template. */
  override_locales: SupportedLanguage[]
}

export interface RenderedEmailTemplate {
  subject: string
  html: string
  text: string
}

export type EmailTemplateDraft = Pick<EmailTemplate, 'subject' | 'html' | 'text' | 'enabled'>

export async function getAdminSettings(): Promise<SettingsResponse> {
  const res = await apiFetch('/api/v1/admin/settings')
  if (!res.ok) {
    const data = (await res.json().catch(() => ({}))) as { error?: string }
    throw new Error(data.error ?? 'Failed to fetch admin settings')
  }
  return res.json() as Promise<SettingsResponse>
}

export class AdminSettingsSaveError extends Error {
  constructor(
    public readonly status: number,
    message: string,
  ) {
    super(message)
    this.name = 'AdminSettingsSaveError'
  }
}

export async function putAdminSettings(
  updates: Record<string, string | null>,
): Promise<{ status: string; changed: string[] }> {
  const res = await apiFetch('/api/v1/admin/settings', {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(updates),
  })
  if (!res.ok) {
    const data = (await res.json().catch(() => ({}))) as { error?: string }
    throw new AdminSettingsSaveError(res.status, data.error ?? 'Failed to update admin settings')
  }
  return res.json() as Promise<{ status: string; changed: string[] }>
}

export async function sendTestEmail(): Promise<{ status: string }> {
  const res = await apiFetch('/api/v1/admin/settings/test-email', { method: 'POST' })
  if (!res.ok) {
    const data = (await res.json().catch(() => ({}))) as { error?: string }
    throw new Error(data.error ?? 'Test email failed')
  }
  return res.json() as Promise<{ status: string }>
}

export async function reloadSettings(): Promise<void> {
  const res = await apiFetch('/api/v1/admin/settings/reload', { method: 'POST' })
  if (!res.ok) {
    const data = (await res.json().catch(() => ({}))) as { error?: string }
    throw new Error(data.error ?? 'Settings reload failed')
  }
}

function emailTemplatePath(key: string, locale: SupportedLanguage, suffix = ''): string {
  return `/api/v1/admin/email/templates/${encodeURIComponent(key)}${suffix}?locale=${locale}`
}

export async function getEmailTemplates(locale: SupportedLanguage): Promise<EmailTemplate[]> {
  const res = await apiFetch(`/api/v1/admin/email/templates?locale=${locale}`)
  if (!res.ok) {
    const data = (await res.json().catch(() => ({}))) as { error?: string }
    throw new Error(data.error ?? 'Failed to fetch email templates')
  }
  const data = (await res.json()) as { templates: EmailTemplate[] }
  return data.templates
}

export async function saveEmailTemplate(
  key: string,
  locale: SupportedLanguage,
  template: EmailTemplateDraft,
): Promise<void> {
  const res = await apiFetch(emailTemplatePath(key, locale), {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(template),
  })
  if (!res.ok) {
    const data = (await res.json().catch(() => ({}))) as { error?: string }
    throw new Error(data.error ?? 'Failed to save email template')
  }
}

export async function previewEmailTemplate(
  key: string,
  locale: SupportedLanguage,
  draft?: EmailTemplateDraft,
): Promise<RenderedEmailTemplate> {
  const res = await apiFetch(emailTemplatePath(key, locale, '/preview'), {
    method: 'POST',
    headers: draft ? { 'Content-Type': 'application/json' } : undefined,
    body: draft ? JSON.stringify(draft) : undefined,
  })
  if (!res.ok) {
    const data = (await res.json().catch(() => ({}))) as { error?: string }
    throw new Error(data.error ?? 'Failed to preview email template')
  }
  return res.json() as Promise<RenderedEmailTemplate>
}

/** Sends the effective template for `locale` to the requesting admin. */
export async function sendEmailTemplateTest(key: string, locale: SupportedLanguage): Promise<void> {
  const res = await apiFetch(emailTemplatePath(key, locale, '/test'), { method: 'POST' })
  if (!res.ok) {
    const data = (await res.json().catch(() => ({}))) as { error?: string }
    throw new Error(data.error ?? 'Failed to send test email')
  }
}

/** Removes the customized version for `locale` only; other languages keep theirs. */
export async function resetEmailTemplate(key: string, locale: SupportedLanguage): Promise<void> {
  const res = await apiFetch(emailTemplatePath(key, locale), { method: 'DELETE' })
  if (!res.ok) {
    const data = (await res.json().catch(() => ({}))) as { error?: string }
    throw new Error(data.error ?? 'Failed to reset email template')
  }
}
