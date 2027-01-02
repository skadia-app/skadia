import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { fetchWeatherStatus, setWeatherSource } from '@/api/geoNotices'
import Toggle from '@/components/Toggle'
import { SettingsSection } from '@/components/ui/SettingsSection'
import { useToast } from '@/lib/toast'

export function WeatherSourcesSection() {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const client = useQueryClient()
  const queryKey = ['geo-notices', 'weather', 'status']
  const status = useQuery({ queryKey, queryFn: fetchWeatherStatus, staleTime: 0 })
  const save = useMutation({
    mutationFn: setWeatherSource,
    onSettled: () => client.invalidateQueries({ queryKey }),
    onError: () => addToast({ type: 'error', title: t('weatherSourceAdmin.saveFailed'), duration: 0 }),
  })
  return (
    <SettingsSection title={t('weatherSourceAdmin.title')} description={t('weatherSourceAdmin.description')}>
      {status.isError ? (
        <p role="alert">{t('weatherSourceAdmin.error')}</p>
      ) : status.isPending ? (
        <p>{t('weatherSourceAdmin.loading')}</p>
      ) : (
        status.data.sources.map(({ key, name, url, enabled }) => (
          <div key={key} className="flex items-center justify-between gap-3">
            <a
              href={url}
              target="_blank"
              rel="noopener noreferrer"
              className="text-sm text-accent-DEFAULT hover:underline"
            >
              {name}
            </a>
            <Toggle
              aria-label={name}
              checked={enabled}
              disabled={save.isPending}
              onChange={next => save.mutate({ key, enabled: next })}
            />
          </div>
        ))
      )}
    </SettingsSection>
  )
}
