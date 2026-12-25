import type { ButtonHTMLAttributes, InputHTMLAttributes, ReactNode } from 'react'

import { ApiError } from '@/api/client'

/** A centred card for the sign-in pages. */
export function AuthCard({ title, children }: { title: string; children: ReactNode }) {
  return (
    <main className="grid min-h-full place-items-center p-6">
      <div className="w-full max-w-sm rounded-xl border border-neutral-200 bg-white p-6 shadow-sm dark:border-neutral-800 dark:bg-neutral-900">
        <p className="text-xs font-semibold tracking-widest text-neutral-400 uppercase">Quiver</p>
        <h1 className="mt-1 text-xl font-semibold tracking-tight">{title}</h1>
        <div className="mt-4 space-y-4 text-sm">{children}</div>
      </div>
    </main>
  )
}

export function Button({ className = '', ...props }: ButtonHTMLAttributes<HTMLButtonElement>) {
  return (
    <button
      className={`w-full rounded-md bg-neutral-900 px-3 py-2 text-sm font-medium text-white hover:bg-neutral-700 disabled:opacity-50 dark:bg-neutral-100 dark:text-neutral-900 dark:hover:bg-neutral-300 ${className}`}
      {...props}
    />
  )
}

export function SecondaryButton({ className = '', ...props }: ButtonHTMLAttributes<HTMLButtonElement>) {
  return (
    <button
      className={`rounded-md border border-neutral-300 px-3 py-1.5 text-sm hover:bg-neutral-100 disabled:opacity-50 dark:border-neutral-700 dark:hover:bg-neutral-800 ${className}`}
      {...props}
    />
  )
}

export function Field({ label, ...props }: { label: string } & InputHTMLAttributes<HTMLInputElement>) {
  return (
    <label className="block">
      <span className="mb-1 block text-neutral-600 dark:text-neutral-400">{label}</span>
      <input
        className="w-full rounded-md border border-neutral-300 bg-transparent px-3 py-2 outline-none focus:border-neutral-900 dark:border-neutral-700 dark:focus:border-neutral-100"
        {...props}
      />
    </label>
  )
}

/** What went wrong, from an API problem or any other error. */
export function ErrorMessage({ error }: { error: unknown }) {
  if (!error) return null
  const message = error instanceof Error ? error.message : 'Something went wrong. Try again.'
  return (
    <p role="alert" className="rounded-md bg-red-50 px-3 py-2 text-red-700 dark:bg-red-950 dark:text-red-300">
      {message}
    </p>
  )
}

/** Whether err means the browser has no sign-in in progress (expired or never started). */
export function needsNewSignIn(err: unknown): boolean {
  return err instanceof ApiError && (err.code === 'sign_in_required' || err.code === 'wrong_stage')
}
