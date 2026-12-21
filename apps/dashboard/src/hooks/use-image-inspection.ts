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
 * What the registry says of the image as it's typed: read once typing settles, and again only for another image,
 * login or cluster. With no login, it's read with the one saved for the service serviceId names, if any. A problem is
 * its ImageProblem; anything else failing is left for the deploy to say.
 */
export function useImageInspection(image: string, login: RegistryLogin | undefined, clusterId: string | undefined, serviceId?: string) {
  const settled = useDeferredValue(useSettled(image.trim(), 600))
  const loginKey = login ? `${login.username}:${quickHash(login.password)}` : ''
  const query = useQuery({
    queryKey: ['image-inspection', settled, loginKey, clusterId, serviceId],
    queryFn: async ({ signal }) => successData(await inspectImage({ image: settled, login, clusterId, serviceId }, { signal })),
    enabled: settled !== '',
    retry: false,
    staleTime: 60_000,
  })
  const problem =
    query.error instanceof ApiError && query.error.status === 422 ? (query.error.problem as ImageProblem | undefined) : undefined
  return {
    image: settled,
    details: settled === image.trim() ? query.data : undefined,
    problem: settled === image.trim() ? problem : undefined,
    reading: image.trim() !== '' && (settled !== image.trim() || query.isFetching),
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
