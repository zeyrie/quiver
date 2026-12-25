import { useQueries, useQuery } from '@tanstack/react-query'
import { createFileRoute, Link } from '@tanstack/react-router'
import { Plus } from 'lucide-react'

import { profilesQuery } from '@/api/machines'
import { profileItemsQuery } from '@/api/profiles'
import { skillsQuery, type Skill } from '@/api/skills'
import { PageHeader } from '@/components/page'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import { ErrorMessage } from '@/components/ui'

interface SkillsSearch {
  archived?: boolean
}

export const Route = createFileRoute('/_app/skills/')({
  validateSearch: (search: Record<string, unknown>): SkillsSearch => ({
    archived: search.archived === true || search.archived === 'true' || undefined,
  }),
  component: Skills,
})

/** The names of the profiles whose own items include this skill, joined in the browser from the profile lists. */
function ProfileBadges({ names }: { names: string[] }) {
  if (names.length === 0) return <span className="text-muted-foreground">—</span>
  return (
    <span className="inline-flex flex-wrap gap-1">
      {names.map((name) => (
        <Badge key={name} variant="secondary">
          {name}
        </Badge>
      ))}
    </span>
  )
}

function SkillRow({ skill, profiles }: { skill: Skill; profiles: string[] }) {
  return (
    <TableRow>
      <TableCell className="min-w-0">
        <Link to="/skills/$slug" params={{ slug: skill.slug }} className="font-medium underline-offset-2 hover:underline">
          {skill.slug}
        </Link>
        {skill.archived_at && (
          <Badge variant="outline" className="ml-2">
            Archived
          </Badge>
        )}
      </TableCell>
      <TableCell className="max-w-md">
        {skill.description ? (
          <span className="line-clamp-2 text-sm" title={skill.description}>
            {skill.description}
          </span>
        ) : (
          <span className="text-muted-foreground">—</span>
        )}
      </TableCell>
      <TableCell className="whitespace-nowrap">v{skill.current_version}</TableCell>
      <TableCell>
        <ProfileBadges names={profiles} />
      </TableCell>
    </TableRow>
  )
}

function Skills() {
  const { archived = false } = Route.useSearch()
  const navigate = Route.useNavigate()
  const list = useQuery(skillsQuery(archived))
  const profiles = useQuery(profilesQuery)
  const profileList = profiles.data ?? []
  const items = useQueries({ queries: profileList.map((p) => profileItemsQuery(p.slug)) })
  const rows = list.data ?? []

  // Which profiles include each skill: a profile's own include items (inheritance isn't shown here).
  const users = new Map<string, string[]>()
  profileList.forEach((p, i) => {
    for (const item of items[i]?.data?.items ?? []) {
      if (item.kind !== 'skill' || item.mode !== 'include' || !item.ref_slug) continue
      const names = users.get(item.ref_slug) ?? []
      if (!names.includes(p.name)) names.push(p.name)
      users.set(item.ref_slug, names)
    }
  })
  const profilesError = profiles.error ?? items.find((q) => q.error)?.error ?? null

  return (
    <div className="mx-auto max-w-5xl space-y-4 p-6 md:p-8">
      <PageHeader
        title="Skills"
        description="Reusable instruction sets installed into each tool's skills directory."
        actions={
          <Button asChild>
            <Link to="/skills/new">
              <Plus className="size-4" aria-hidden="true" />
              New skill
            </Link>
          </Button>
        }
      />

      <div className="flex items-center gap-2 text-sm">
        <Checkbox
          id="show-archived"
          checked={archived}
          onCheckedChange={(checked) => void navigate({ search: checked === true ? { archived: true } : {} })}
        />
        <label htmlFor="show-archived">Show archived</label>
      </div>

      <ErrorMessage error={list.error} />
      <ErrorMessage error={profilesError} />

      {list.isSuccess && rows.length === 0 ? (
        <div className="rounded-xl border p-6 text-sm text-muted-foreground">
          No skills yet.{' '}
          <Link to="/skills/new" className="underline">
            Create one
          </Link>
          .
        </div>
      ) : (
        <div className="overflow-x-auto rounded-xl border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Name</TableHead>
                <TableHead>Description</TableHead>
                <TableHead>Version</TableHead>
                <TableHead>Profiles</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {rows.map((s) => (
                <SkillRow key={s.slug} skill={s} profiles={users.get(s.slug) ?? []} />
              ))}
            </TableBody>
          </Table>
        </div>
      )}
    </div>
  )
}
