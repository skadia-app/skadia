import { describe, expect, it } from 'vitest'
import { Resampler, SAMPLE_RATE } from './resampler'

function tone(frequency: number, rate: number, seconds: number): Float32Array {
  return Float32Array.from({ length: rate * seconds }, (_, i) => 0.5 * Math.sin((2 * Math.PI * frequency * i) / rate))
}

function resample(input: Float32Array, rate: number, block: number): Int16Array {
  const resampler = new Resampler(rate)
  const output: number[] = []
  for (let i = 0; i < input.length; i += block) output.push(...resampler.push(input.subarray(i, i + block)))
  return Int16Array.from(output)
}

/** Loudness without the first and last moments, where the filter sees silence. */
function level(pcm: Int16Array): number {
  const inner = pcm.subarray(200, -200)
  return Math.sqrt(inner.reduce((sum, sample) => sum + sample * sample, 0) / inner.length) / 32767
}

describe.each([8_000, 16_000, 22_050, 44_100, 48_000, 96_000])('from %i Hz', rate => {
  it('keeps the length and the tones of speech', () => {
    const output = resample(tone(1_000, rate, 1), rate, 1_024)
    expect(Math.abs(output.length - SAMPLE_RATE)).toBeLessThan(40)
    expect(level(output)).toBeCloseTo(0.5 / Math.SQRT2, 2)
  })
})

it('removes tones that 16 kHz cannot hold instead of turning them into noise', () => {
  expect(level(resample(tone(11_000, 48_000, 1), 48_000, 1_024))).toBeLessThan(0.002)
})

it('gives the same audio however the blocks are cut', () => {
  const input = tone(440, 44_100, 0.5)
  const whole = resample(input, 44_100, input.length)
  expect(resample(input, 44_100, 1_024)).toEqual(whole)
  expect(resample(input, 44_100, 7)).toEqual(whole)
})

it('clips what is too loud', () => {
  const loud = new Float32Array(4_800).fill(3)
  expect(Math.max(...resample(loud, 48_000, 1_024))).toBe(32_767)
})
