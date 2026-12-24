# Browser tests

These drive the dashboard in Chromium, with [Playwright](https://playwright.dev), against the real thing: the Velrod you built, with Postgres and a two-node Kubernetes cluster of its own in Docker. Velrod logs in to the nodes over SSH and deploys to them as it does to servers, so nothing is mocked.

They need Linux, Docker, Go and the repository's pnpm. Install the browser once, then run them from the repository's root:

```sh
pnpm --filter @velrod/e2e exec playwright install --only-shell chromium
pnpm nx e2e @velrod/e2e
```

That builds Velrod, starts everything, runs the tests and takes it all down again. The first run downloads the images it needs. Leave Docker alone meanwhile: starting or stopping other containers changes the machine's network, on which Chromium drops its requests. After a failure, `pnpm --filter @velrod/e2e exec playwright show-report report` shows what the browser did at each step, and `logs/` has what Velrod's API and worker said.

## Writing tests

[`tests/setup.ts`](./tests/setup.ts) runs first: it creates the admin and connects the cluster, both through the dashboard. Every other test starts signed in as that admin and makes a project of its own, so tests run in any order, side by side. [`tests/velrod.ts`](./tests/velrod.ts) has what they share. Each test also fails on any error in the browser's console, which includes anything the dashboard's Content-Security-Policy refuses.

To try a test again without starting everything each time, build Velrod with `pnpm nx build @velrod/server`, then keep the lab running in another terminal, in this directory:

```sh
node lab/start.ts
```

Once it says where Velrod is, run `pnpm exec playwright test --project=setup` once, then any test as often as you like:

```sh
pnpm exec playwright test --no-deps canvas
```

Ctrl+C takes the lab down. A full run needs a new one, so stop it first.
