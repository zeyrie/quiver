import { useCallback, useEffect, useRef, useState, type ReactNode } from 'react'

import { cn } from '@/lib/utils'

const CLEAR_AFTER_MS = 6_000

/**
 * Announces a save, archive or delete result politely (role="status") and clears it after 6 s. Render `node`
 * wherever it should appear.
 */
export function useStatus(): { announce: (msg: string) => void; node: ReactNode } {
  const [msg, setMsg] = useState('')
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null)

  const announce = useCallback((next: string) => {
    if (timer.current) clearTimeout(timer.current)
    setMsg(next)
    timer.current = setTimeout(() => setMsg(''), CLEAR_AFTER_MS)
  }, [])

  useEffect(() => {
    return () => {
      if (timer.current) clearTimeout(timer.current)
    }
  }, [])

  const node = (
    <p role="status" aria-live="polite" className={cn('text-sm text-muted-foreground', !msg && 'sr-only')}>
      {msg}
    </p>
  )
  return { announce, node }
}
