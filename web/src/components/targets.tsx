import { Badge } from '@/components/ui/badge'
import { TARGETS, targetLabel } from '@/lib/targets'

/** The targets a fragment or profile applies to: "All tools" for null or an empty list, else a badge each. */
export function TargetBadges({ targets }: { targets: string[] | null | undefined }) {
  if (!targets || targets.length === 0) return <Badge variant="secondary">All tools</Badge>
  const ordered = TARGETS.filter((t) => targets.includes(t))
  return (
    <span className="inline-flex flex-wrap gap-1">
      {ordered.map((t) => (
        <Badge key={t} variant="secondary">
          {targetLabel(t)}
        </Badge>
      ))}
    </span>
  )
}

export interface TargetPickerProps {
  value: string[] | null
  onChange: (targets: string[]) => void
  /** For fragments: an "All tools" checkbox that sends [] (which the API reads as every target). */
  allowAll?: boolean
  legend?: string
}

/** A fieldset of target checkboxes, in canonical order. */
export function TargetPicker({ value, onChange, allowAll = false, legend = 'Targets' }: TargetPickerProps) {
  const all = allowAll && (value === null || value.length === 0)
  const selected = (t: string) => all || !!value?.includes(t)

  const toggle = (t: string, on: boolean) => {
    const current = TARGETS.filter((x) => selected(x))
    const next = on ? [...current, t] : current.filter((x) => x !== t)
    onChange(TARGETS.filter((x) => next.includes(x)))
  }

  return (
    <fieldset className="text-sm">
      <legend className="mb-1 text-muted-foreground">{legend}</legend>
      <div className="flex flex-wrap gap-x-4 gap-y-2">
        {allowAll && (
          <label className="inline-flex items-center gap-1.5">
            <input
              type="checkbox"
              checked={all}
              onChange={(e) => onChange(e.target.checked ? [] : [...TARGETS])}
            />
            All tools
          </label>
        )}
        {TARGETS.map((t) => (
          <label key={t} className="inline-flex items-center gap-1.5">
            <input
              type="checkbox"
              checked={selected(t)}
              disabled={all}
              onChange={(e) => toggle(t, e.target.checked)}
            />
            {targetLabel(t)}
          </label>
        ))}
      </div>
    </fieldset>
  )
}
