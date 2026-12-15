import { useSyncExternalStore } from 'react'
import { I18nextProvider, useTranslation } from 'react-i18next'
import {
  dismissLanguageFailure,
  getFailedLanguage,
  i18n,
  setLanguagePreference,
  subscribeToLanguageFailure,
} from './i18n'
import { LANGUAGE_OPTIONS } from './languages'

function LanguageFailure() {
  const { t } = useTranslation()
  const failed = useSyncExternalStore(subscribeToLanguageFailure, getFailedLanguage)
  if (!failed) return null
  const language = LANGUAGE_OPTIONS.find(option => option.code === failed)?.nativeLabel
  return (
    <div role="alert" className="fixed inset-x-0 bottom-0 z-[100] bg-amber-100 p-2 text-center text-amber-950">
      {t('common.languageLoadFailed', { language })}{' '}
      <button type="button" className="cursor-pointer underline" onClick={() => void setLanguagePreference(failed)}>
        {t('common.retry')}
      </button>{' '}
      <button type="button" className="cursor-pointer underline" onClick={dismissLanguageFailure}>
        {t('common.close')}
      </button>
    </div>
  )
}

export function I18nProvider({ children }: { children: React.ReactNode }) {
  return (
    <I18nextProvider i18n={i18n}>
      <LanguageFailure />
      {children}
    </I18nextProvider>
  )
}
