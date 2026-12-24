import { describe, expect, it, beforeEach } from 'vitest'
import { i18n } from '@/i18n/i18n'
import type { Device } from '@/api/hardware'
import { deviceTypeBadgeLabel, hardwareDeviceName } from './deviceUtils'

describe('deviceTypeBadgeLabel', () => {
  beforeEach(() => i18n.changeLanguage('de'))

  it('localizes known device types', () => {
    expect(deviceTypeBadgeLabel('heart_rate', i18n.t)).toBe(i18n.t('devicePages.deviceTypes.heart_rate'))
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
