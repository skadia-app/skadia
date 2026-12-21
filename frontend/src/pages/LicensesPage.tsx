import { useTranslation } from 'react-i18next'
import { AboutSkadia } from '@/components/AboutSkadia'

export default function LicensesPage() {
  const { t } = useTranslation()
  return (
    <main className="mx-auto w-full min-w-0 max-w-3xl space-y-6 px-4 py-8 sm:py-12">
      <h1 className="text-2xl font-semibold text-neutral-900 dark:text-neutral-100">{t('about.title')}</h1>
      <AboutSkadia />
    </main>
  )
}
