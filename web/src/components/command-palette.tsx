import { useQuery } from '@tanstack/react-query'
import { useNavigate } from '@tanstack/react-router'
import { FileText, FolderTree, Home, Monitor, Plus, KeyRound, BookOpen, type LucideIcon } from 'lucide-react'
import type { ReactNode } from 'react'

import { instructionsQuery } from '@/api/instructions'
import { skillsQuery } from '@/api/skills'
import {
  CommandDialog,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
  CommandSeparator,
} from '@/components/ui/command'

interface PageLink {
  to: string
  label: string
  icon: LucideIcon
}

const pages: PageLink[] = [
  { to: '/', label: 'Home', icon: Home },
  { to: '/instructions', label: 'Instructions', icon: FileText },
  { to: '/skills', label: 'Skills', icon: BookOpen },
  { to: '/profiles', label: 'Profiles', icon: FolderTree },
  { to: '/machines', label: 'Machines', icon: Monitor },
  { to: '/sessions', label: 'Sessions', icon: KeyRound },
]

// Routes that exist so far; /profiles arrives with Part C.
const knownRoutes = [
  '/',
  '/instructions',
  '/skills',
  '/machines',
  '/sessions',
  '/instructions/new',
  '/skills/new',
]
const knowsRoute = (to: string) =>
  knownRoutes.some((r) => to === r || to.startsWith('/instructions/') || to.startsWith('/skills/'))

/**
 * The command palette (⌘K). Pages and actions are always listed; instruction fragments and skills load while it is
 * open. Part C adds a Profiles group and a "New profile" action the same way: one more `CommandGroup` in `groups`.
 */
export function CommandPalette({ open, onOpenChange }: { open: boolean; onOpenChange: (open: boolean) => void }) {
  const navigate = useNavigate()
  const instructions = useQuery({ ...instructionsQuery(false), enabled: open })
  const skills = useQuery({ ...skillsQuery(false), enabled: open })

  const go = (to: string) => {
    onOpenChange(false)
    // /profiles arrives with Part C; until then its route type doesn't exist.
    if (knowsRoute(to)) void navigate({ to: to as never })
    else window.location.assign(to)
  }

  const groups: { key: string; node: ReactNode }[] = [
    {
      key: 'pages',
      node: (
        <CommandGroup heading="Pages">
          {pages.map((p) => (
            <CommandItem key={p.to} value={`page ${p.label}`} onSelect={() => go(p.to)}>
              <p.icon className="size-4" aria-hidden="true" />
              {p.label}
            </CommandItem>
          ))}
        </CommandGroup>
      ),
    },
    {
      key: 'instructions',
      node: (instructions.data?.length ?? 0) > 0 ? (
        <CommandGroup heading="Instructions">
          {instructions.data?.map((f) => (
            <CommandItem
              key={f.slug}
              value={`instruction ${f.title} ${f.slug}`}
              keywords={[f.slug]}
              onSelect={() => go(`/instructions/${f.slug}`)}
            >
              <FileText className="size-4" aria-hidden="true" />
              <span className="truncate">{f.title}</span>
              <span className="ml-auto font-mono text-xs text-muted-foreground">{f.slug}</span>
            </CommandItem>
          ))}
        </CommandGroup>
      ) : null,
    },
    {
      key: 'skills',
      node: (skills.data?.length ?? 0) > 0 ? (
        <CommandGroup heading="Skills">
          {skills.data?.map((s) => (
            <CommandItem
              key={s.slug}
              value={`skill ${s.slug} ${s.description}`}
              keywords={[s.slug]}
              onSelect={() => go(`/skills/${s.slug}`)}
            >
              <BookOpen className="size-4" aria-hidden="true" />
              <span className="truncate">{s.slug}</span>
              {s.description && (
                <span className="ml-auto truncate text-xs text-muted-foreground">{s.description}</span>
              )}
            </CommandItem>
          ))}
        </CommandGroup>
      ) : null,
    },
    {
      key: 'actions',
      node: (
        <CommandGroup heading="Actions">
          <CommandItem value="New instruction fragment" onSelect={() => go('/instructions/new')}>
            <Plus className="size-4" aria-hidden="true" />
            New instruction fragment
          </CommandItem>
          <CommandItem value="New skill" onSelect={() => go('/skills/new')}>
            <Plus className="size-4" aria-hidden="true" />
            New skill
          </CommandItem>
        </CommandGroup>
      ),
    },
  ]

  return (
    <CommandDialog open={open} onOpenChange={onOpenChange} title="Search" description="Jump to a page or item">
      <CommandInput placeholder="Search pages, items and actions…" aria-label="Search" />
      <CommandList>
        <CommandEmpty>Nothing found.</CommandEmpty>
        {groups.map((g, i) => (
          <div key={g.key} className="contents">
            {i > 0 && g.node && <CommandSeparator />}
            {g.node}
          </div>
        ))}
      </CommandList>
    </CommandDialog>
  )
}
