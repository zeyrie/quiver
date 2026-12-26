import { useQuery } from '@tanstack/react-query'
import { useNavigate } from '@tanstack/react-router'
import { BookOpen, FileText, FolderTree, Home, KeyRound, Monitor, Plus, type LucideIcon } from 'lucide-react'
import type { ReactNode } from 'react'

import { instructionsQuery } from '@/api/instructions'
import { profilesQuery } from '@/api/profiles'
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

/** Where a palette item goes: a static route, or one of the detail pages with its param. */
type Target =
  | { to: '/' | '/instructions' | '/skills' | '/profiles' | '/machines' | '/sessions' | '/instructions/new' | '/skills/new'; search?: { new: true } }
  | { to: '/instructions/$slug'; params: { slug: string } }
  | { to: '/skills/$slug'; params: { slug: string } }
  | { to: '/profiles/$slug'; params: { slug: string } }

interface PageLink {
  to: '/' | '/instructions' | '/skills' | '/profiles' | '/machines' | '/sessions'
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

/**
 * The command palette (⌘K). Pages and actions are always listed; instruction fragments, skills and profiles load
 * while it is open. Each group is one entry in `groups`.
 */
export function CommandPalette({ open, onOpenChange }: { open: boolean; onOpenChange: (open: boolean) => void }) {
  const navigate = useNavigate()
  const instructions = useQuery({ ...instructionsQuery(false), enabled: open })
  const skills = useQuery({ ...skillsQuery(false), enabled: open })
  const profiles = useQuery({ ...profilesQuery, enabled: open })

  const go = (target: Target) => {
    onOpenChange(false)
    switch (target.to) {
      case '/instructions/$slug':
        void navigate({ to: target.to, params: target.params })
        break
      case '/skills/$slug':
        void navigate({ to: target.to, params: target.params })
        break
      case '/profiles/$slug':
        void navigate({ to: target.to, params: target.params })
        break
      case '/profiles':
        void navigate({ to: target.to, search: target.search ?? {} })
        break
      case '/':
      case '/instructions':
      case '/skills':
      case '/machines':
      case '/sessions':
      case '/instructions/new':
      case '/skills/new':
        void navigate({ to: target.to })
        break
    }
  }

  const groups: { key: string; node: ReactNode }[] = [
    {
      key: 'pages',
      node: (
        <CommandGroup heading="Pages">
          {pages.map((p) => (
            <CommandItem key={p.to} value={`page ${p.label}`} onSelect={() => go({ to: p.to })}>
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
              onSelect={() => go({ to: '/instructions/$slug', params: { slug: f.slug } })}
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
              onSelect={() => go({ to: '/skills/$slug', params: { slug: s.slug } })}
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
      key: 'profiles',
      node: (profiles.data?.length ?? 0) > 0 ? (
        <CommandGroup heading="Profiles">
          {profiles.data?.map((p) => (
            <CommandItem
              key={p.slug}
              value={`profile ${p.name} ${p.slug}`}
              keywords={[p.slug]}
              onSelect={() => go({ to: '/profiles/$slug', params: { slug: p.slug } })}
            >
              <FolderTree className="size-4" aria-hidden="true" />
              <span className="truncate">{p.name}</span>
              <span className="ml-auto font-mono text-xs text-muted-foreground">{p.slug}</span>
            </CommandItem>
          ))}
        </CommandGroup>
      ) : null,
    },
    {
      key: 'actions',
      node: (
        <CommandGroup heading="Actions">
          <CommandItem value="New instruction fragment" onSelect={() => go({ to: '/instructions/new' })}>
            <Plus className="size-4" aria-hidden="true" />
            New instruction fragment
          </CommandItem>
          <CommandItem value="New skill" onSelect={() => go({ to: '/skills/new' })}>
            <Plus className="size-4" aria-hidden="true" />
            New skill
          </CommandItem>
          <CommandItem value="New profile" onSelect={() => go({ to: '/profiles', search: { new: true } })}>
            <Plus className="size-4" aria-hidden="true" />
            New profile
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
