import { Link } from '@tanstack/react-router'
import type { Service } from '@/api/api.gen'
import {
  DataTable,
  DataTableBody,
  DataTableCell,
  DataTableHeader,
  DataTableRow,
  DataTableRowHeader,
} from '@/components/data-table'
import { StateBadge } from '@/components/state-badge'
import { TableHead, TableRow } from '@/components/ui/table'
import { ServiceIcon } from '@/components/service-icon'
import { privateAddress, releaseSummary, serviceState, shortImage } from '@/lib/services'
import { textLink } from '@/lib/styles'
import { cn } from '@/lib/utils'

/**
 * The project's services, a row each: how it is, its replicas, image and address, and its latest release. Its name
 * opens it in the panel beside the list, and the row stays marked while it's open there.
 */
export function ServiceList({
  projectId,
  projectName,
  services,
  open,
}: {
  projectId: string
  projectName: string
  services: Service[]
  open?: string
}) {
  return (
    // Named apart from the section around it, which a landmark's name has to be
    <DataTable caption={`${projectName}'s services`}>
      <DataTableHeader>
        <TableRow>
          <TableHead scope="col" className="px-4">
            Service
          </TableHead>
          <TableHead scope="col">State</TableHead>
          <TableHead scope="col">Replicas</TableHead>
          <TableHead scope="col">Image</TableHead>
          <TableHead scope="col">Address</TableHead>
          <TableHead scope="col">Latest release</TableHead>
        </TableRow>
      </DataTableHeader>
      <DataTableBody>
        {services.map((s) => {
          const address = privateAddress(s)
          const status = s.status
          return (
            // The open one's tint is the hover's, which its muted text keeps 4.5:1 on, with its name underlined
            <DataTableRow key={s.id} className={cn(s.id === open && 'bg-muted/50')}>
              <DataTableRowHeader>
                <span className="flex min-w-0 items-center gap-2">
                  <ServiceIcon service={s} className="size-4 shrink-0 text-muted-foreground" />
                  <Link
                    to="/projects/$projectId"
                    params={{ projectId }}
                    search={(prev) => ({ ...prev, service: s.id, tab: undefined, release: undefined })}
                    data-service-link={s.id}
                    aria-current={s.id === open ? 'true' : undefined}
                    className={cn(textLink(), 'min-w-0 font-medium wrap-anywhere aria-[current=true]:underline')}
                  >
                    {s.name}
                  </Link>
                </span>
              </DataTableRowHeader>
              <DataTableCell label="State">
                <StateBadge state={serviceState(s)} />
              </DataTableCell>
              <DataTableCell label="Replicas" className="tabular-nums">
                {status && s.live ? (
                  <>
                    {/* Read out as a count, where "2/2" could be read as a date */}
                    <span aria-hidden="true">
                      {status.ready}/{status.desired}
                    </span>
                    <span className="sr-only">
                      {status.ready} of {status.desired} ready
                    </span>
                  </>
                ) : (
                  <span className="text-muted-foreground">None</span>
                )}
              </DataTableCell>
              <DataTableCell label="Image">
                <span className="font-mono text-xs wrap-anywhere">{shortImage(s.settings.image)}</span>
              </DataTableCell>
              <DataTableCell label="Address">
                {address ? (
                  <span className="font-mono text-xs wrap-anywhere">{address}</span>
                ) : (
                  <span className="text-muted-foreground">No ports</span>
                )}
              </DataTableCell>
              <DataTableCell label="Latest release">
                {s.latest ? releaseSummary(s.latest) : <span className="text-muted-foreground">None yet</span>}
              </DataTableCell>
            </DataTableRow>
          )
        })}
      </DataTableBody>
    </DataTable>
  )
}
