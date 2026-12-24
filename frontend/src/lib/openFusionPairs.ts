/** The most open pairs one request returns, and so the most that are counted. */
export const OPEN_PAIRS_LIMIT = 100

/** The number of open pairs to show: with a full list there may be more of them. */
export function openPairCountLabel(count: number): string {
  return count >= OPEN_PAIRS_LIMIT ? `${OPEN_PAIRS_LIMIT - 1}+` : String(count)
}
