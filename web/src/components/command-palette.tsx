import { useQuery } from '@tanstack/react-query'
import { useNavigate } from '@tanstack/react-router'
import { FileText, FolderTree, Home, Monitor, Plus, KeyRound, BookOpen, type LucideIcon } from 'lucide-react'
import type { ReactNode } from 'react'

import { instructionsQuery } from '@/api/instructions'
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

// Routes that exist so far; /skills and /profiles arrive with Parts B and C.
const knownRoutes = ['/', '/instructions', '/machines', '/sessions', '/instructions/new']
const knowsRoute = (to: string) => knownRoutes.some((r) => to === r || to.startsWith('/instructions/'))

/**
 * The command palette (⌘K). Pages and actions are always listed; the instruction fragments load while it is open.
 * Parts B and C add a group (and a "New …" action) by adding one `CommandGroup` to the list in `renderGroups`.
 */
export function CommandPalette({ open, onOpenChange }: { open: boolean; onOpenChange: (open: boolean) => void }) {
  const navigate = useNavigate()
  const instructions = useQuery({ ...instructionsQuery(false), enabled: open })

  const go = (to: string) => {
    onOpenChange(false)
    // /skills and /profiles arrive with Parts B and C; until then their route types don't exist.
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
      key: 'actions',
      node: (
        <CommandGroup heading="Actions">
          <CommandItem value="New instruction fragment" onSelect={() => go('/instructions/new')}>
            <Plus className="size-4" aria-hidden="true" />
            New instruction fragment
          </CommandItem>
        </CommandGroup>
      ),
    },
  ]

  return (
    <CommandDialog open={open} onOpenChange={onOpenChange} title="Search" description="Jump to a page or item">
      <CommandInput placeholder="Search pages, instructions and actions…" aria-label="Search" />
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
