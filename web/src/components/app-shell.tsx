import { useQuery } from '@tanstack/react-query'
import { Link, useRouterState } from '@tanstack/react-router'
import { BookOpen, FileText, FolderTree, KeyRound, Menu, Monitor, Search, type LucideIcon } from 'lucide-react'
import { useEffect, useState, type ReactNode } from 'react'

import { meQuery } from '@/api/auth'
import { metaQuery, versionLabel } from '@/api/meta'
import { CommandPalette } from '@/components/command-palette'
import { SignOutButton } from '@/components/sign-out'
import { Button } from '@/components/ui/button'
import { Sheet, SheetContent, SheetHeader, SheetTitle } from '@/components/ui/sheet'
import { cn } from '@/lib/utils'

interface NavItem {
  to: string
  label: string
  icon: LucideIcon
  exact?: boolean
}

// The sidebar, in the order docs/02-architecture.md lists the library.
const nav: NavItem[] = [
  { to: '/instructions', label: 'Instructions', icon: FileText },
  { to: '/skills', label: 'Skills', icon: BookOpen },
  { to: '/profiles', label: 'Profiles', icon: FolderTree },
  { to: '/machines', label: 'Machines', icon: Monitor },
  { to: '/sessions', label: 'Sessions', icon: KeyRound },
]

// Routes that exist so far: /skills and /profiles arrive with Parts B and C. Until then their links are plain
// anchors, so the router's path types stay honest; Parts B and C switch them to <Link>.
const existing = new Set(['/', '/instructions', '/machines', '/sessions'])

const linkClass =
  'flex items-center gap-2 rounded-md px-2.5 py-2 text-sm text-muted-foreground outline-none transition-colors hover:bg-accent hover:text-accent-foreground focus-visible:ring-[3px] focus-visible:ring-ring/50'

function NavLinks({ onNavigate }: { onNavigate?: () => void }) {
  const pathname = useRouterState({ select: (s) => s.location.pathname })
  return (
    <nav aria-label="Main" className="flex flex-col gap-0.5">
      {nav.map((item) => {
        const active = pathname === item.to || pathname.startsWith(`${item.to}/`)
        const props = { className: cn(linkClass, active && 'bg-accent font-medium text-foreground'), 'aria-current': active ? ('page' as const) : undefined }
        return existing.has(item.to) ? (
          <Link key={item.to} to={item.to} onClick={onNavigate} {...props}>
            <item.icon className="size-4" aria-hidden="true" />
            {item.label}
          </Link>
        ) : (
          <a key={item.to} href={item.to} onClick={onNavigate} {...props}>
            <item.icon className="size-4" aria-hidden="true" />
            {item.label}
          </a>
        )
      })}
    </nav>
  )
}

/** The signed-in user and server version at the bottom of the sidebar. */
function AccountFooter() {
  const me = useQuery(meQuery)
  const meta = useQuery(metaQuery)
  return (
    <div className="space-y-2 border-t pt-3 text-sm">
      <div className="min-w-0">
        {me.data && (
          <p className="truncate font-medium" title={me.data.email}>
            {me.data.display_name || me.data.username}
          </p>
        )}
        {meta.data && <p className="truncate text-xs text-muted-foreground">Server {versionLabel(meta.data)}</p>}
      </div>
      <SignOutButton />
    </div>
  )
}

/**
 * The console's frame: a fixed sidebar from md up, a top bar with a menu (Sheet) below md, a skip link, and the
 * main column. ⌘K/Ctrl+K opens the command palette from anywhere.
 */
export function AppShell({ children }: { children: ReactNode }) {
  const [paletteOpen, setPaletteOpen] = useState(false)
  const [navOpen, setNavOpen] = useState(false)
  const pathname = useRouterState({ select: (s) => s.location.pathname })

  // Close the mobile nav when the route changes.
  useEffect(() => {
    setNavOpen(false)
  }, [pathname])

  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault()
        setPaletteOpen((o) => !o)
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [])

  return (
    <div className="flex h-full min-h-full flex-col md:flex-row">
      <a
        href="#main"
        className="sr-only rounded-md bg-background px-3 py-2 text-sm font-medium focus:not-sr-only focus:absolute focus:top-2 focus:left-2 focus:z-50 focus:ring-[3px] focus:ring-ring/50"
      >
        Skip to content
      </a>

      {/* Fixed sidebar from md up. */}
      <aside className="hidden w-60 shrink-0 flex-col gap-4 border-r bg-sidebar p-3 text-sidebar-foreground md:flex">
        <div className="flex items-center justify-between gap-2">
          <Link to="/" className="rounded-md px-1.5 py-1 text-base font-semibold tracking-tight focus-visible:ring-[3px] focus-visible:ring-ring/50">
            Quiver
          </Link>
        </div>
        <Button
          variant="outline"
          size="sm"
          className="justify-start gap-2 text-muted-foreground"
          onClick={() => setPaletteOpen(true)}
        >
          <Search className="size-4" aria-hidden="true" />
          Search…
          <kbd className="ml-auto rounded border px-1 font-mono text-[10px] text-muted-foreground">⌘K</kbd>
        </Button>
        <div className="flex-1 overflow-y-auto">
          <NavLinks />
        </div>
        <AccountFooter />
      </aside>

      {/* Top bar below md. */}
      <header className="flex items-center gap-2 border-b bg-sidebar p-2 md:hidden">
        <Button
          variant="ghost"
          size="icon"
          aria-label="Open navigation"
          onClick={() => setNavOpen(true)}
        >
          <Menu className="size-5" aria-hidden="true" />
        </Button>
        <Link to="/" className="text-base font-semibold tracking-tight">
          Quiver
        </Link>
        <Button
          variant="ghost"
          size="icon"
          className="ml-auto"
          aria-label="Search"
          onClick={() => setPaletteOpen(true)}
        >
          <Search className="size-5" aria-hidden="true" />
        </Button>
      </header>

      <Sheet open={navOpen} onOpenChange={setNavOpen}>
        <SheetContent side="left" className="w-72 p-4">
          <SheetHeader className="p-0">
            <SheetTitle>Quiver</SheetTitle>
          </SheetHeader>
          <div className="flex-1 overflow-y-auto">
            <NavLinks onNavigate={() => setNavOpen(false)} />
          </div>
          <AccountFooter />
        </SheetContent>
      </Sheet>

      <main id="main" className="min-w-0 flex-1">
        {children}
      </main>

      <CommandPalette open={paletteOpen} onOpenChange={setPaletteOpen} />
    </div>
  )
}
