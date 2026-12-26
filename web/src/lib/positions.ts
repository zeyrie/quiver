// Instruction fragment order (docs/04-api.md#instructions): positions are between -1,000,000 and 1,000,000.
// Reordering changes as few positions as possible: one new position between the new neighbours when there is
// room for it, otherwise the whole list is renumbered 0, 1000, 2000, ….

export const POSITION_MIN = -1_000_000
export const POSITION_MAX = 1_000_000
const STEP = 1000

export interface Positioned {
  slug: string
  position: number
}

/** The position for an item added at the end: the current maximum plus 1000 (0 for an empty list), capped. */
export function nextPosition(list: readonly { position: number }[]): number {
  if (list.length === 0) return 0
  const max = Math.max(...list.map((i) => i.position))
  return Math.min(max + STEP, POSITION_MAX)
}

const clamp = (n: number) => Math.max(POSITION_MIN, Math.min(POSITION_MAX, n))

/** Moves the item at `from` to `to` (indices into `list`, the order the list shows) and returns only the changed items. */
export function reorder<T extends Positioned>(list: readonly T[], from: number, to: number): Positioned[] {
  const items = list.slice()
  const [moved] = items.splice(from, 1)
  items.splice(to, 0, moved)
  if (to === from) return []

  const prev = to > 0 ? items[to - 1].position : null
  const next = to < items.length - 1 ? items[to + 1].position : null

  // A position strictly between the new neighbours, or just inside the end bound.
  let position: number | null = null
  if (prev === null && next === null) {
    position = 0
  } else if (prev === null) {
    const candidate = clamp(next! - STEP)
    if (candidate < next!) position = candidate
  } else if (next === null) {
    const candidate = clamp(prev + STEP)
    if (candidate > prev) position = candidate
  } else if (next - prev >= 2) {
    position = Math.floor((prev + next) / 2)
  }

  if (position !== null) {
    return position === moved.position ? [] : [{ slug: moved.slug, position }]
  }

  // No room between the neighbours: renumber the whole list and keep only what changed.
  const changes: Positioned[] = []
  items.forEach((item, i) => {
    const p = i * STEP
    if (p !== item.position) changes.push({ slug: item.slug, position: p })
  })
  return changes
}
