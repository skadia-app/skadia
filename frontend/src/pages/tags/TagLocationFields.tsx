import { useTranslation } from 'react-i18next'
import ZoneEditor from '@/components/ZoneEditor'
import { LocationPinMiniMap } from './LocationPinMiniMap'
import type { TagLocationState } from './useTagLocation'

export function TagLocationFields({ location }: { location: TagLocationState }) {
  const { t } = useTranslation()
  const {
    isLocationTag,
    setIsLocationTag,
    locationLat,
    setLocationLat,
    locationLng,
    setLocationLng,
    locationType,
    setLocationType,
    zoneData,
    onZoneChange,
    onCoordinatesChange,
  } = location
  return (
    <div className="border border-neutral-200 dark:border-neutral-800 rounded-xl overflow-hidden">
      <button
        type="button"
        onClick={() => setIsLocationTag(!isLocationTag)}
        className="w-full flex items-center justify-between px-4 py-3 text-sm font-medium text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800/50 transition-colors cursor-pointer"
      >
        <span className="flex items-center gap-2">
          <svg className="w-4 h-4 text-neutral-400" viewBox="0 0 20 20" fill="currentColor">
            <path
              fillRule="evenodd"
              d="M9.69 18.933l.003.001C9.89 19.02 10 19 10 19s.11.02.308-.066l.002-.001.006-.003.018-.008a5.741 5.741 0 00.281-.14c.186-.096.446-.24.757-.433.62-.384 1.445-.966 2.274-1.765C15.302 15.957 17 13.514 17 10c0-3.866-3.582-7-8-7S2 6.134 2 10c0 3.514 1.698 5.957 3.355 7.584a13.731 13.731 0 002.273 1.765 11.842 11.842 0 00.757.433 5.766 5.766 0 00.282.14l.018.008.006.003zM10 11.25a1.25 1.25 0 100-2.5 1.25 1.25 0 000 2.5z"
              clipRule="evenodd"
            />
          </svg>
          <span>{t('tagsPage.form.location')}</span>
          {isLocationTag && locationLat && locationLng && (
            <span className="text-xs font-normal text-accent-DEFAULT">
              {parseFloat(locationLat).toFixed(4)}, {parseFloat(locationLng).toFixed(4)}
            </span>
          )}
        </span>
        <div className="flex items-center gap-2">
          <span
            className={`w-9 h-5 rounded-full transition-colors flex items-center ${isLocationTag ? 'bg-accent-DEFAULT' : 'bg-neutral-200 dark:bg-neutral-700'}`}
          >
            <span
              className={`w-4 h-4 rounded-full bg-white shadow mx-0.5 transition-transform ${isLocationTag ? 'translate-x-4' : ''}`}
            />
          </span>
        </div>
      </button>

      {isLocationTag && (
        <div className="px-4 py-3 border-t border-neutral-200 dark:border-neutral-800 space-y-4">
          {/* Coordinate inputs and map are only shown in point mode. */}
          {locationType === 'pin' && (
            <>
              <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('tagsPage.form.pinHint')}</p>
              <LocationPinMiniMap
                lat={locationLat ? parseFloat(locationLat) : null}
                lng={locationLng ? parseFloat(locationLng) : null}
                onCoordinatesChange={onCoordinatesChange}
              />
              <div className="flex items-center gap-3">
                <div className="flex-1">
                  <label className="block text-xs text-neutral-500 dark:text-neutral-400 mb-1">
                    {t('tagsPage.form.latitude')}
                  </label>
                  <input
                    type="number"
                    step="any"
                    min="-90"
                    max="90"
                    value={locationLat}
                    onChange={e => setLocationLat(e.target.value)}
                    placeholder={t('tagsPage.form.latitudePlaceholder')}
                    className="w-full px-2 py-1.5 text-sm rounded-lg border border-neutral-200 dark:border-neutral-700 bg-transparent text-neutral-900 dark:text-neutral-100 outline-none focus:border-accent-400"
                  />
                </div>
                <div className="flex-1">
                  <label className="block text-xs text-neutral-500 dark:text-neutral-400 mb-1">
                    {t('tagsPage.form.longitude')}
                  </label>
                  <input
                    type="number"
                    step="any"
                    min="-180"
                    max="180"
                    value={locationLng}
                    onChange={e => setLocationLng(e.target.value)}
                    placeholder={t('tagsPage.form.longitudePlaceholder')}
                    className="w-full px-2 py-1.5 text-sm rounded-lg border border-neutral-200 dark:border-neutral-700 bg-transparent text-neutral-900 dark:text-neutral-100 outline-none focus:border-accent-400"
                  />
                </div>
              </div>
            </>
          )}

          {/* Location type: pin / radius / polygon */}
          <div>
            <label className="block text-xs font-medium text-neutral-600 dark:text-neutral-400 mb-2">
              {t('tagsPage.form.locationType')}
            </label>
            <div className="flex items-center gap-2">
              {/* Pin */}
              <button
                type="button"
                onClick={() => setLocationType('pin')}
                className={`flex items-center gap-1.5 px-3 py-2 rounded-lg text-xs font-medium border transition-colors cursor-pointer ${
                  locationType === 'pin'
                    ? 'bg-accent-DEFAULT text-white border-accent-DEFAULT'
                    : 'border-neutral-200 dark:border-neutral-700 text-neutral-600 dark:text-neutral-400 hover:border-accent-400'
                }`}
                title={t('tagsPage.form.locationTypes.pinTitle')}
              >
                <svg className="w-3.5 h-3.5" viewBox="0 0 20 20" fill="currentColor">
                  <path
                    fillRule="evenodd"
                    d="M9.69 18.933l.003.001C9.89 19.02 10 19 10 19s.11.02.308-.066l.002-.001.006-.003.018-.008a5.741 5.741 0 00.281-.14c.186-.096.446-.24.757-.433.62-.384 1.445-.966 2.274-1.765C15.302 15.957 17 13.514 17 10c0-3.866-3.582-7-8-7S2 6.134 2 10c0 3.514 1.698 5.957 3.355 7.584a13.731 13.731 0 002.273 1.765 11.842 11.842 0 00.757.433 5.766 5.766 0 00.282.14l.018.008.006.003zM10 11.25a1.25 1.25 0 100-2.5 1.25 1.25 0 000 2.5z"
                    clipRule="evenodd"
                  />
                </svg>
                {t('tagsPage.form.locationTypes.pinTitle')}
              </button>

              {/* Radius */}
              <button
                type="button"
                onClick={() => setLocationType('circle')}
                className={`flex items-center gap-1.5 px-3 py-2 rounded-lg text-xs font-medium border transition-colors cursor-pointer ${
                  locationType === 'circle'
                    ? 'bg-accent-DEFAULT text-white border-accent-DEFAULT'
                    : 'border-neutral-200 dark:border-neutral-700 text-neutral-600 dark:text-neutral-400 hover:border-accent-400'
                }`}
                title={t('tagsPage.form.locationTypes.circleTitle')}
              >
                <svg className="w-3.5 h-3.5" viewBox="0 0 20 20" fill="currentColor">
                  <path
                    fillRule="evenodd"
                    d="M 10 18a8 8 0 100-16 8 8 0 000 16zm0-2a6 6 0 100-12 6 6 0 000 12z"
                    clipRule="evenodd"
                  />
                </svg>
                {t('tagsPage.form.locationTypes.circleTitle')}
              </button>

              {/* Polygon */}
              <button
                type="button"
                onClick={() => setLocationType('polygon')}
                className={`flex items-center gap-1.5 px-3 py-2 rounded-lg text-xs font-medium border transition-colors cursor-pointer ${
                  locationType === 'polygon'
                    ? 'bg-accent-DEFAULT text-white border-accent-DEFAULT'
                    : 'border-neutral-200 dark:border-neutral-700 text-neutral-600 dark:text-neutral-400 hover:border-accent-400'
                }`}
                title={t('tagsPage.form.locationTypes.polygonTitle')}
              >
                <svg className="w-3.5 h-3.5" viewBox="0 0 20 20" fill="currentColor">
                  <path
                    fillRule="evenodd"
                    d="M3 3a1 1 0 000 2h1.22l.305 1.222a.997.997 0 00.01.042l1.358 5.43-.893.892C3.74 12.846 4.632 14 6 14h11a1 1 0 100-2H6.414l1-1H14a1 1 0 00.894-.553l3-6A1 1 0 0017 3H3z"
                    clipRule="evenodd"
                  />
                </svg>
                {t('tagsPage.form.locationTypes.polygonTitle')}
              </button>
            </div>
          </div>

          {/* ZoneEditor appears only for radius or polygon */}
          {(locationType === 'circle' || locationType === 'polygon') && (
            <div className="border-t border-neutral-200 dark:border-neutral-800 pt-3">
              <p className="text-xs text-neutral-500 dark:text-neutral-400 mb-2">
                {locationType === 'circle' ? t('tagsPage.form.circleHint') : t('tagsPage.form.polygonHint')}
              </p>
              <ZoneEditor
                value={{
                  ...zoneData,
                  mode: locationType === 'polygon' ? 'polygon' : 'circle',
                }}
                onChange={onZoneChange}
                enableHoles
                hideModeSwitcher
              />
            </div>
          )}
        </div>
      )}
    </div>
  )
}
