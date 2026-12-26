// Instruction fragment positions (docs/04-api.md#instructions) are between -1,000,000 and 1,000,000. A new fragment
// goes at the end; reordering is the server's job (PUT /instructions/order).

const POSITION_MAX = 1_000_000
const STEP = 1000

/** The position for an item added at the end: the current maximum plus 1000 (0 for an empty list), capped. */
export function nextPosition(list: readonly { position: number }[]): number {
  if (list.length === 0) return 0
  const max = Math.max(...list.map((i) => i.position))
  return Math.min(max + STEP, POSITION_MAX)
}
