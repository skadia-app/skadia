import { expect, it } from 'vitest'
import { durationTicks } from './durationTicks'

const minutes = (n: number) => n * 60
const hours = (n: number) => n * 3600

it.each([
  ['nothing', 0, minutes(1), minutes(1)],
  ['a few minutes', minutes(7), minutes(2), minutes(8)],
  ['an hour', hours(1), minutes(15), hours(1)],
  ['more than an hour', hours(1.1), hours(1), hours(2)],
  ['some hours', hours(3.2), hours(1), hours(4)],
  ['exactly five steps', hours(10), hours(2), hours(10)],
  ['a year', hours(555.6), hours(200), hours(600)],
  ['many years', hours(6100), hours(2000), hours(8000)],
])('puts the ticks for %s at whole minutes or hours', (_, seconds, interval, max) => {
  expect(durationTicks(seconds)).toEqual({ interval, max })
})
