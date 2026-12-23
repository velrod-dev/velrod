import type { DnsRecord } from '@/api/api.gen'
import { CopyButton } from '@/components/copy-button'
import { DataTable, DataTableBody, DataTableCell, DataTableHeader, DataTableRow, DataTableRowHeader } from '@/components/data-table'
import { TableHead, TableRow } from '@/components/ui/table'
import { cn } from '@/lib/utils'

// The DNS records a name needs, each part to copy into wherever its DNS is kept
export function DnsRecords({ of, records }: { of: string; records: DnsRecord[] }) {
  return (
    <DataTable caption={`DNS records for ${of}`}>
      <DataTableHeader>
        <TableRow>
          <TableHead scope="col" className="px-4">
            Name
          </TableHead>
          <TableHead scope="col">Type</TableHead>
          <TableHead scope="col">Value</TableHead>
        </TableRow>
      </DataTableHeader>
      <DataTableBody>
        {records.map((r) => (
          <DataTableRow key={r.value}>
            <DataTableRowHeader className="font-normal @xl:py-2">
              <Copyable text={r.name} />
            </DataTableRowHeader>
            <DataTableCell label="Type">{r.type}</DataTableCell>
            <DataTableCell label="Value" className="@max-xl:items-center">
              <Copyable text={r.value} whole />
            </DataTableCell>
          </DataTableRow>
        ))}
      </DataTableBody>
    </DataTable>
  )
}

// whole keeps it on one line, as an address broken over two is easily misread
const Copyable = ({ text, whole = false }: { text: string; whole?: boolean }) => (
  <span className="flex min-w-0 items-center gap-1">
    <span className={cn('min-w-0 font-mono text-xs', whole ? 'whitespace-nowrap' : 'whitespace-normal wrap-anywhere')}>{text}</span>
    <CopyButton text={text} label={`Copy ${text}`} />
  </span>
)
