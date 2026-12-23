// Multiplies the opacity a map style gives a layer with the one the user sets.
import { isRecord } from '@/lib/isRecord'

const isStop = (stop: unknown): stop is [unknown, number] => Array.isArray(stop) && typeof stop[1] === 'number'

/** The parts of an expression that are expressions themselves, not lists of values to compare with. */
function operands(expression: unknown[]): unknown[] {
  if (expression[0] === 'literal') return []
  if (expression[0] !== 'match') return expression
  return expression.filter((_, i) => i < 2 || i % 2 === 1 || i === expression.length - 1)
}

const usesZoom = (value: unknown): boolean =>
  Array.isArray(value) && (value[0] === 'zoom' || operands(value).some(usesZoom))

/** An object with stops, as styles had them before expressions. */
function scaleFunction(value: Record<string, unknown>, factor: number): unknown {
  // The value of the feature itself is used here, which cannot be multiplied.
  const { type, stops } = value
  if (type === 'identity' || !Array.isArray(stops) || stops.length === 0 || !stops.every(isStop)) return null
  return {
    ...value,
    stops: stops.map(([at, opacity]) => [at, opacity * factor]),
    // Counts for features without a value.
    ...(value.property !== undefined && { default: (typeof value.default === 'number' ? value.default : 1) * factor }),
  }
}

function scaleExpression(value: unknown[], factor: number): unknown {
  // A missing value counts as the default, which is opaque. An error inside the
  // expression cannot be caught: such a feature keeps the default without the factor.
  if (!usesZoom(value)) return ['*', factor, ['number', value, 1]]
  // The zoom level may only stand in the outermost curve, so the factor goes into its results.
  const [operator] = value
  if (operator === 'let') {
    const result = value.at(-1)
    const scaledResult = usesZoom(result) ? scaleOpacity(result, factor) : null
    return scaledResult === null ? null : [...value.slice(0, -1), scaledResult]
  }
  const first = operator === 'step' ? 2 : 4
  if (operator !== 'step' && operator !== 'interpolate') return null
  const scaled = value.map((part, i) => (i >= first && i % 2 === 0 ? scaleOpacity(part, factor) : part))
  return scaled.includes(null) ? null : scaled
}

/**
 * The opacity of a layer times `factor`. Null when it is written in a way that
 * cannot be multiplied.
 */
export function scaleOpacity(value: unknown, factor: number): unknown {
  if (value === undefined) return factor
  if (typeof value === 'number') return value * factor
  if (Array.isArray(value)) return scaleExpression(value, factor)
  return isRecord(value) ? scaleFunction(value, factor) : null
}
