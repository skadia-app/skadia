import { describe, expect, it, beforeEach } from 'vitest'
import { i18n } from '@/i18n/i18n'
import type { Device } from '@/api/hardware'
import { deviceTypeBadgeLabel, hardwareDeviceName, hardwareDeviceOption } from './deviceUtils'

describe('deviceTypeBadgeLabel', () => {
  beforeEach(() => i18n.changeLanguage('de'))

  it('localizes known device types', () => {
    expect(deviceTypeBadgeLabel('heart_rate', i18n.t)).toBe(i18n.t('devicePages.deviceTypes.heart_rate'))
  })

  it('names every category of apps an app', () => {
    expect(deviceTypeBadgeLabel('app_running_power', i18n.t)).toBe('App')
    expect(deviceTypeBadgeLabel('app_new_category', i18n.t)).toBe('App')
  })

  it('does not expose unknown backend device type tokens', () => {
    expect(deviceTypeBadgeLabel('new_backend_device_type', i18n.t)).toBe(i18n.t('devicePages.deviceTypes.unknown'))
  })
})

describe('hardwareDeviceName', () => {
  const device = (fields: Partial<Device>) => ({ id: 'device-1', ...fields }) as Device

  it('prefers the own name, then the product, then the manufacturer', () => {
    const known = { product_name: 'Synthetic Unit', manufacturer: 'Synthetic Maker' }
    expect(hardwareDeviceName(device({ custom_name: 'My unit', ...known }))).toBe('My unit')
    expect(hardwareDeviceName(device(known))).toBe('Synthetic Unit')
    expect(hardwareDeviceName(device({ manufacturer: 'Synthetic Maker' }))).toBe('Synthetic Maker')
  })

  it('skips placeholders of the decoder and ends with the given text or the id', () => {
    const invalid = device({ product_name: 'GarminProductInvalid', manufacturer: 'ManufacturerInvalid' })
    expect(hardwareDeviceName(invalid, 'Unknown device')).toBe('Unknown device')
    expect(hardwareDeviceName(invalid)).toBe('device-1')
  })
})

describe('hardwareDeviceOption', () => {
  const pod = { id: 'device-1', product_name: 'Synthetic pod' } as Device

  it('marks an app in every language, also with its own name', async () => {
    for (const language of ['de', 'en', 'fr', 'it', 'es']) {
      await i18n.changeLanguage(language)
      expect(hardwareDeviceOption({ ...pod, device_types: ['stride_speed_distance'] }, i18n.t)).toBe('Synthetic pod')
      const app = { ...pod, device_types: ['app_running_power'] }
      expect(hardwareDeviceOption(app, i18n.t)).toMatch(/^Synthetic pod \(app\)$/i)
      expect(hardwareDeviceOption({ ...app, custom_name: 'Mine' }, i18n.t)).toMatch(/^Mine \(app\)$/i)
    }
  })
})
