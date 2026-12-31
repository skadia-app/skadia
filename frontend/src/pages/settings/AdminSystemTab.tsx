import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { ADMIN_ENCRYPTION_KEY, ADMIN_SETTINGS_KEY } from '@/lib/queryKeys'
import { getAdminSettings } from '@/api/adminSettings'
import { isSmtpDeliveryConfigured } from './admin-system/settingsValues'
import { AdminSettingsContext } from './admin-system/controls'
import { SmtpSection } from './admin-system/SmtpSection'
import { EmailTemplatesSection } from './admin-system/EmailTemplatesSection'
import { RegistrationSection } from './admin-system/RegistrationSection'
import { SocialLoginSection } from './admin-system/SocialLoginSection'
import { FilesystemSection } from './admin-system/FilesystemSection'
import { EncryptionSection } from './admin-system/EncryptionSection'

export default function AdminSystemTab() {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const {
    data: settings,
    isLoading,
    isError,
    error,
    refetch,
  } = useQuery({
    queryKey: ADMIN_SETTINGS_KEY,
    queryFn: getAdminSettings,
    staleTime: 60_000,
  })

  function handleSaved() {
    void queryClient.invalidateQueries({ queryKey: ADMIN_ENCRYPTION_KEY })
    return queryClient.invalidateQueries({ queryKey: ADMIN_SETTINGS_KEY })
  }

  const smtpConfigured = isSmtpDeliveryConfigured({
    host: settings?.smtp?.host?.value ?? '',
    port: settings?.smtp?.port?.value ?? '',
    username: settings?.smtp?.username?.value ?? '',
    password: settings?.smtp?.password?.has_value ? '***' : (settings?.smtp?.password?.value ?? ''),
    from: settings?.smtp?.from?.value ?? '',
    tlsMode: settings?.smtp?.tls?.value ?? '',
    allowUnencryptedAuth: settings?.smtp?.allow_unencrypted_auth?.value === 'true',
  })

  if (isLoading) {
    return (
      <div className="flex items-center justify-center py-16 text-neutral-400 text-sm">
        {t('settings.adminSystem.loading')}
      </div>
    )
  }

  if (isError) {
    return (
      <div className="flex flex-col items-center justify-center py-16 gap-3">
        <p className="text-red-500 text-sm">
          {error instanceof Error ? error.message : t('settings.adminSystem.loadFailed')}
        </p>
        <button
          type="button"
          onClick={() => refetch()}
          className="text-sm text-neutral-900 dark:text-neutral-100 underline decoration-accent-DEFAULT underline-offset-2 cursor-pointer transition-colors"
        >
          {t('common.retry')}
        </button>
      </div>
    )
  }

  return (
    <AdminSettingsContext.Provider value={settings ?? null}>
      <div className="space-y-6">
        <SmtpSection settings={settings ?? null} onSaved={handleSaved} />
        <EmailTemplatesSection smtpConfigured={smtpConfigured} />
        <RegistrationSection settings={settings ?? null} smtpConfigured={smtpConfigured} onSaved={handleSaved} />
        <SocialLoginSection settings={settings ?? null} onSaved={handleSaved} />
        <FilesystemSection settings={settings ?? null} onSaved={handleSaved} />
        <EncryptionSection />
      </div>
    </AdminSettingsContext.Provider>
  )
}
