import { defineConfig } from 'orval'

// Generates the typed API client and TanStack Query helpers from the shared contract
export default defineConfig({
  velrod: {
    input: { target: '../../packages/api/openapi.yaml' },
    output: {
      mode: 'single',
      target: 'src/api/api.gen.ts',
      client: 'react-query',
      httpClient: 'fetch',
      override: {
        // Our fetch wrapper throws on error responses, so queries fail instead of resolving to an error body
        mutator: { path: 'src/api/fetch.ts', name: 'apiFetch' },
        // Route loaders prefetch and components read with useSuspenseQuery
        query: { useSuspenseQuery: true },
      },
    },
  },
})
