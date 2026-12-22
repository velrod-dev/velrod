import { useQuery } from '@tanstack/react-query'
import { useDeferredValue, useEffect, useState } from 'react'
import { inspectImage, type ImageProblem, type RegistryLogin } from '@/api/api.gen'
import { ApiError, successData } from '@/api/fetch'

// A string's quick hash, so a password changes what's cached without being kept in the query's key as it is
function quickHash(text: string) {
  let h = 2166136261
  for (let i = 0; i < text.length; i++) h = Math.imul(h ^ text.charCodeAt(i), 16777619)
  return (h >>> 0).toString(36)
}

/**
 * A registry login as it's typed. A registry may count each wrong one, and it shouldn't see parts of a token, so it's
 * done, and may be tried, only once its fields have been left, or it was pasted.
 */
export function useRegistryLogin() {
  const [typed, setTyped] = useState<RegistryLogin>({ username: '', password: '' })
  const [done, setDone] = useState(true)
  return {
    typed,
    // Both of it or nothing, as only that is a login
    given: typed.username && typed.password ? typed : undefined,
    done,
    change: (next: RegistryLogin, pasted: boolean) => {
      setTyped(next)
      setDone(pasted)
    },
    finish: () => setDone(true),
  }
}

export type RegistryLoginInput = ReturnType<typeof useRegistryLogin>

/**
 * What the registry says of the image as it's typed: read once typing settles, and again only for another image,
 * login or cluster, once that login is done. With no login, it's read with the one saved for the service serviceId
 * names, if any. A problem is its ImageProblem; anything else failing is left for the deploy to say.
 */
export function useImageInspection(
  image: string,
  { given: login, done }: RegistryLoginInput,
  clusterId: string | undefined,
  serviceId?: string,
) {
  const settled = useDeferredValue(useSettled(image.trim(), 600))
  const awaitsLogin = image.trim() !== '' && login !== undefined && !done
  const loginKey = login ? `${login.username}:${quickHash(login.password)}` : ''
  const query = useQuery({
    queryKey: ['image-inspection', settled, loginKey, clusterId, serviceId],
    queryFn: async ({ signal }) => successData(await inspectImage({ image: settled, login, clusterId, serviceId }, { signal })),
    enabled: settled !== '' && !awaitsLogin,
    retry: false,
    staleTime: 60_000,
  })
  const problem =
    query.error instanceof ApiError && query.error.status === 422 ? (query.error.problem as ImageProblem | undefined) : undefined
  return {
    image: settled,
    details: settled === image.trim() ? query.data : undefined,
    problem: settled === image.trim() ? problem : undefined,
    // Still to be said, as it is while it awaits the login too
    reading: awaitsLogin || (image.trim() !== '' && (settled !== image.trim() || query.isFetching)),
    awaitsLogin,
  }
}

// The value once it's stopped changing for ms
function useSettled<T>(value: T, ms: number) {
  const [settled, setSettled] = useState(value)
  useEffect(() => {
    const timer = setTimeout(() => setSettled(value), ms)
    return () => clearTimeout(timer)
  }, [value, ms])
  return settled
}

/**
 * Whether the registry login's fields show: as the person leaves them, and open once the registry asks for a login,
 * so they're in reach to give one. They open again the next time it asks.
 */
export function useLoginFold(asked: boolean) {
  const [open, setOpen] = useState(false)
  const [wasAsked, setWasAsked] = useState(false)
  if (asked !== wasAsked) {
    setWasAsked(asked)
    if (asked) setOpen(true)
  }
  return [open, setOpen] as const
}
