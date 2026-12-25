import { useRouterState } from '@tanstack/react-router'
import { useEffect, useRef } from 'react'

// A page navigated to can announce something once, such as "Created version 1": the previous page unmounts
// before its status message can be read, so the message travels in the router's history state.
declare module '@tanstack/react-router' {
  interface HistoryState {
    announce?: string
  }
}

/**
 * Announces `state.announce` (set by `navigate({ to, state: { announce } })`) once, when this page opens. It is
 * announced once per mounted page: returning to the same history entry doesn't repeat it.
 */
export function useArrivalAnnouncement(announce: (msg: string) => void) {
  const message = useRouterState({ select: (s) => s.location.state.announce })
  const last = useRef<string | null>(null)
  const announceRef = useRef(announce)
  announceRef.current = announce
  useEffect(() => {
    if (typeof message !== 'string' || message === '' || message === last.current) return
    last.current = message
    announceRef.current(message)
  }, [message])
}
