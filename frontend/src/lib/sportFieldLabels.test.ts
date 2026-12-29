import { readFileSync } from 'node:fs'
import { expect, it } from 'vitest'
import { fieldUnit, formatPace100m, formatPace500m } from './sportFieldLabels'
import { SPORT_DEFS } from './sportTaxonomy'

it('matches the recording details in chat for every cadence unit', () => {
  const units = JSON.parse(readFileSync('../services/api/internal/agent/tools/testdata/cadence_units.json', 'utf8'))
  expect(Object.fromEntries(SPORT_DEFS.map(({ sportType }) => [sportType, fieldUnit('cadence', sportType)]))).toEqual(
    units,
  )
})

it('rounds the pace of swimming and rowing to whole seconds', () => {
  expect(formatPace100m(100 / 119.7)).toBe('2:00 min/100m')
  expect(formatPace100m(100 / 95.6)).toBe('1:36 min/100m')
  expect(formatPace500m(500 / 119.7)).toBe('2:00 min/500m')
  expect(formatPace500m(0)).toBe('—')
})
