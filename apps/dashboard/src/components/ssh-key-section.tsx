import { useId, type ReactNode } from 'react'
import { useGetSSHKeySuspense } from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { CopyButton } from '@/components/copy-button'

// Single-quotes a value for POSIX shells, so the command stays safe whatever the key holds
const shellQuote = (value: string) => `'${value.replaceAll("'", `'\\''`)}'`

const authorizeCommand = (publicKey: string) =>
  `mkdir -p ~/.ssh && chmod 700 ~/.ssh && echo ${shellQuote(publicKey)} >> ~/.ssh/authorized_keys && chmod 600 ~/.ssh/authorized_keys`

// What a node needs before Velrod can log in: its public key in the SSH user's authorized_keys
export function SSHKeySection({
  instructions = 'Velrod logs in with its own key. On the node, run this as the SSH user you enter below:',
}: {
  instructions?: ReactNode
}) {
  const { data: key } = useGetSSHKeySuspense({ query: { select: (res) => successData(res) } })
  const command = authorizeCommand(key.publicKey)
  // A page can show it more than once, like on two steps of a form
  const headingId = useId()

  return (
    <section aria-labelledby={headingId} className="flex flex-col gap-3 rounded-lg border p-4">
      <div className="flex flex-col gap-1">
        <h3 id={headingId} className="text-sm font-medium">
          Authorize Velrod's SSH key
        </h3>
        <p className="text-sm text-muted-foreground">{instructions}</p>
      </div>
      <CodeBlock text={command} copyLabel="Copy command" />
      {/* The command is what most people need, so the raw key waits behind a disclosure */}
      <details className="text-sm">
        <summary className="w-fit cursor-pointer rounded-sm text-muted-foreground outline-ring/50 hover:text-foreground focus-visible:outline-3">
          Public key and fingerprint
        </summary>
        <div className="mt-3 flex flex-col gap-2">
          <CodeBlock text={key.publicKey} copyLabel="Copy key" />
          <p className="text-muted-foreground">
            Fingerprint <code className="font-mono wrap-anywhere text-foreground">{key.fingerprint}</code>
          </p>
        </div>
      </details>
    </section>
  )
}

// Wraps anywhere instead of scrolling, so the whole key and command stay visible
function CodeBlock({ text, copyLabel }: { text: string; copyLabel: string }) {
  return (
    <div className="flex flex-col items-start gap-2">
      <pre className="w-full rounded-md bg-muted px-3 py-2 font-mono text-[0.8125rem] whitespace-pre-wrap wrap-anywhere">
        <code>{text}</code>
      </pre>
      <CopyButton text={text}>{copyLabel}</CopyButton>
    </div>
  )
}
