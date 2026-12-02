import { defineConfig } from 'orval'

// Generates the typed API client and TanStack Query helpers from the shared contract
export default defineConfig({
  yore: {
    input: { target: '../../packages/api/openapi.yaml' },
    output: {
      mode: 'single',
      target: 'src/api/api.gen.ts',
      client: 'react-query',
      httpClient: 'fetch',
    },
  },
})
