import { useQuery } from '@tanstack/react-query'
import { createFileRoute, Link } from '@tanstack/react-router'

import { meQuery } from '@/api/auth'
import { instructionsQuery } from '@/api/instructions'
import { machinesQuery, profilesQuery } from '@/api/machines'
import { metaQuery, versionLabel } from '@/api/meta'
import { skillsQuery } from '@/api/skills'
import { PageHeader, Section } from '@/components/page'
import { ErrorMessage } from '@/components/ui'

export const Route = createFileRoute('/_app/')({
  component: Home,
})

function Home() {
  const me = useQuery(meQuery)
  const meta = useQuery(metaQuery)
  const instructions = useQuery(instructionsQuery())
  const skills = useQuery(skillsQuery())
  const profiles = useQuery(profilesQuery)
  const machines = useQuery(machinesQuery)
  return (
    <div className="mx-auto max-w-4xl space-y-6 p-6 md:p-8">
      <PageHeader title="Quiver" description="Skills, instructions and profiles for every machine you use." />
      <Section>
        {me.isPending && <p className="text-sm text-muted-foreground">Loading…</p>}
        <ErrorMessage error={me.error} />
        {me.data && (
          <dl className="grid grid-cols-[8rem_1fr] gap-y-2 text-sm">
            <dt className="text-muted-foreground">Signed in as</dt>
            <dd className="font-medium">{me.data.display_name || me.data.username}</dd>
            <dt className="text-muted-foreground">Email</dt>
            <dd>{me.data.email}</dd>
            <dt className="text-muted-foreground">Role</dt>
            <dd>{me.data.role === 'owner' ? 'Owner (server admin)' : 'Member'}</dd>
          </dl>
        )}
      </Section>
      <Section title="Your library">
        <ul className="grid gap-2 text-sm sm:grid-cols-2 lg:grid-cols-4">
          <li>
            <Link to="/instructions" className="block rounded-md border p-3 hover:bg-accent focus-visible:ring-[3px] focus-visible:ring-ring/50">
              <span className="text-lg font-semibold">{instructions.data?.length ?? '—'}</span>{' '}
              instruction fragments
            </Link>
          </li>
          <li>
            {/* /skills and /profiles arrive in Parts B and C; plain links keep this page typed before then. */}
            <a href="/skills" className="block rounded-md border p-3 hover:bg-accent focus-visible:ring-[3px] focus-visible:ring-ring/50">
              <span className="text-lg font-semibold">{skills.data?.length ?? '—'}</span> skills
            </a>
          </li>
          <li>
            <a href="/profiles" className="block rounded-md border p-3 hover:bg-accent focus-visible:ring-[3px] focus-visible:ring-ring/50">
              <span className="text-lg font-semibold">{profiles.data?.length ?? '—'}</span> profiles
            </a>
          </li>
          <li>
            <Link to="/machines" className="block rounded-md border p-3 hover:bg-accent focus-visible:ring-[3px] focus-visible:ring-ring/50">
              <span className="text-lg font-semibold">{machines.data?.length ?? '—'}</span> machines
            </Link>
          </li>
        </ul>
        <p className="mt-3 text-sm">
          <Link to="/auth/device" className="underline">
            Approve a machine
          </Link>
        </p>
      </Section>
      <p className="text-xs text-muted-foreground">{meta.data && `Server ${versionLabel(meta.data)}`}</p>
    </div>
  )
}
