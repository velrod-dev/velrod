import type { ReactNode } from 'react'
import type { Volume } from '@/api/api.gen'
import { ago } from '@/lib/format'
import { holds, whereIs } from '@/lib/volumes'

/** A volume in a list: its name, what children say of it, what it holds and where, and why Velrod couldn't delete it. */
export function VolumeItem({ volume: v, menu, children }: { volume: Volume; menu?: ReactNode; children: ReactNode }) {
  return (
    <li className="flex items-start gap-2 border-b px-3 py-3 text-sm last:border-b-0">
      <div className="flex min-w-0 flex-1 flex-col gap-1">
        <span className="font-medium wrap-anywhere">{v.name}</span>
        <p className="text-pretty wrap-anywhere">{children}</p>
        <p className="text-pretty wrap-anywhere text-muted-foreground">
          {holds(v)}, {whereIs(v)}
          {v.readAt ? `, read ${ago(v.readAt)}` : ''}.
        </p>
        {v.problem ? <p className="text-pretty wrap-anywhere">{v.problem}</p> : null}
      </div>
      {menu}
    </li>
  )
}
