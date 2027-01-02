"""Where a recording can be cut without splitting a word. Lengths are in samples."""

from typing import NamedTuple

import numpy as np

RATE = 16000
SPEECH = 3 * RATE  # After this much speech a short pause is enough.
SHORT_PAUSE = RATE * 6 // 10
LONG_PAUSE = RATE * 12 // 10  # Enough after a single word.
KEEP = RATE // 2  # Stays open at the end, in case a word has just begun.
FORCED = 30 * RATE  # From here on something is always cut off.
FORCED_FROM = 20 * RATE
EDGE = RATE // 4  # Silence kept around speech for the recognition.
WINDOW = RATE // 4
DIVISIBLE = 4 * RATE  # Shorter speech is not worth a second try in halves.


class Segment(NamedTuple):
    start: int
    end: int


def quietest(pcm: np.ndarray, start: int, end: int) -> int:
    """Middle of the quietest window in the range."""
    energy = np.concatenate(([0.0], np.cumsum(np.square(pcm[start:end], dtype=np.float64))))
    return start + int(np.argmin(energy[WINDOW:] - energy[:-WINDOW])) + WINDOW // 2


def choose_cut(pcm: np.ndarray, speech: list[Segment], final: bool) -> int:
    """Number of samples from the start that can be finished now."""
    total = len(pcm)
    if final:
        return total
    if not speech:
        return max(0, total - KEEP)
    cut = spoken = 0
    for i, (start, end) in enumerate(speech):
        spoken += end - start
        last = i == len(speech) - 1
        following = total if last else speech[i + 1].start
        pause = following - end
        if pause >= LONG_PAUSE or (pause >= SHORT_PAUSE and spoken >= SPEECH):
            cut = end + pause // 2
            if last:
                cut = max(cut, total - KEEP)
    if cut:
        return cut
    # Silence before the first word never has to wait for a pause. The rest
    # stays below the limit, so a backlog always shrinks.
    silence = max(0, speech[0].start - KEEP)
    return quietest(pcm, FORCED_FROM, FORCED) if total - silence >= FORCED else silence


def halves(pcm: np.ndarray) -> list[np.ndarray]:
    """Two parts, neither shorter than a third, or none if it is too short."""
    total = len(pcm)
    if total < DIVISIBLE:
        return []
    middle = quietest(pcm, total // 3, total * 2 // 3)
    return [pcm[:middle], pcm[middle:]]


def spoken_part(pcm: np.ndarray, speech: list[Segment], cut: int) -> np.ndarray:
    """Speech before the cut with short edges. Longer silence is left out,
    because the models invent text for it."""
    parts: list[list[int]] = []
    for start, end in speech:
        if start >= cut:
            break
        start, end = max(0, start - EDGE), min(cut, end + EDGE)
        if parts and start <= parts[-1][1]:
            parts[-1][1] = end
        else:
            parts.append([start, end])
    return np.concatenate([pcm[start:end] for start, end in parts]) if parts else pcm[:0]
