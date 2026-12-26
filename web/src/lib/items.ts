// Profile items, for display only. The server is the authority: the manifest preview comes from
// GET /profiles/{slug}/manifest, and item validation happens on save. These helpers only say what the Items tab
// shows and what the "Add…" picker offers.

import type { ProfileItem } from '@/api/profiles'

export type ItemKind = 'skill' | 'instruction_fragment'

export type EffectiveState = 'own' | 'inherited' | 'excluded'

/** One item as the Items tab lists it. `item` is the profile's own item for `own` and `excluded` rows. */
export interface EffectiveItem {
  kind: ItemKind
  ref_id: string
  ref_slug: string
  ref_label: string
  state: EffectiveState
  /**
   * Whether the parent includes the same `kind:ref_id`. An own include overrides the parent's (for example with a
   * pin), which is the only case where excluding it here makes sense; an exclude with no parent include is an
   * orphan that excludes nothing.
   */
  inheritedToo: boolean
  /** The pin of the item that gives the row its content (the own item, or the parent's for an inherited row). */
  pin?: ProfileItem['pin']
  item?: ProfileItem
}

function itemKind(item: { kind: string }): ItemKind | null {
  return item.kind === 'skill' || item.kind === 'instruction_fragment' ? item.kind : null
}

/**
 * What a profile resolves to, as rows: the parent's includes, minus the profile's excludes, plus the profile's
 * includes. Each row is `own` (an include of this profile), `inherited` (an include of the parent, unless this
 * profile excludes it) or `excluded` (an exclude of this profile; struck through in the UI). This mirrors the
 * display of inheritance only — the manifest preview comes from the server.
 */
export function effectiveItems(
  own: readonly ProfileItem[],
  parentItems: readonly ProfileItem[],
): EffectiveItem[] {
  const ownByKey = new Map(own.map((it) => [`${it.kind}:${it.ref_id}`, it]))
  const parentIncludes = new Set(
    parentItems.filter((p) => itemKind(p) !== null && p.mode === 'include').map((p) => `${p.kind}:${p.ref_id}`),
  )
  const rows: EffectiveItem[] = []
  const seen = new Set<string>()

  // Parent includes first, in the parent's order: inherited, or excluded when this profile excludes them.
  for (const p of parentItems) {
    const kind = itemKind(p)
    if (!kind || p.mode !== 'include') continue
    const key = `${p.kind}:${p.ref_id}`
    const mine = ownByKey.get(key)
    if (mine?.mode === 'exclude') {
      rows.push({
        kind,
        ref_id: p.ref_id,
        ref_slug: p.ref_slug,
        ref_label: p.ref_label,
        state: 'excluded',
        inheritedToo: true,
        item: mine,
      })
      seen.add(key)
    } else if (!mine) {
      rows.push({
        kind,
        ref_id: p.ref_id,
        ref_slug: p.ref_slug,
        ref_label: p.ref_label,
        state: 'inherited',
        inheritedToo: true,
        pin: p.pin,
      })
      seen.add(key)
    }
    // An own include overrides the inherited one and is listed below as an own row.
  }

  // This profile's own items, in their stored order.
  for (const it of own) {
    const kind = itemKind(it)
    if (!kind) continue
    const key = `${it.kind}:${it.ref_id}`
    if (seen.has(key)) continue
    seen.add(key)
    if (it.mode === 'exclude') {
      rows.push({
        kind,
        ref_id: it.ref_id,
        ref_slug: it.ref_slug,
        ref_label: it.ref_label,
        state: 'excluded',
        inheritedToo: parentIncludes.has(key),
        item: it,
      })
    } else {
      rows.push({
        kind,
        ref_id: it.ref_id,
        ref_slug: it.ref_slug,
        ref_label: it.ref_label,
        state: 'own',
        inheritedToo: parentIncludes.has(key),
        pin: it.pin,
        item: it,
      })
    }
  }
  return rows
}

interface PickableRef {
  id: string
  slug: string
  archived?: boolean | string | null
}

/**
 * The skills or fragments a profile can still add: not archived, and not already in the profile's own items (any
 * own item of that kind, include or exclude — the server refuses a duplicate kind + reference).
 */
export function pickable<T extends PickableRef>(
  all: readonly T[],
  own: readonly ProfileItem[],
  kind: ItemKind,
  archivedOf: (entry: T) => boolean = (entry) => entry.archived === true,
): T[] {
  const taken = new Set(own.filter((it) => it.kind === kind).map((it) => it.ref_id))
  return all.filter((entry) => !taken.has(entry.id) && !archivedOf(entry))
}
