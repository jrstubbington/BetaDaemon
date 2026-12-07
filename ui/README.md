# BetaDaemon Command Center UI

React 19 + TypeScript + Vite PWA for BetaDaemon (`:5173` in development, proxied `/api` to Go core on `:8080`).

## Commands

Run from repo root (`--prefix ui`) or inside `ui/`:

```sh
npm ci --prefix ui       # Install locked dependencies
npm run dev --prefix ui  # Start Vite dev server
npm run test --prefix ui # Run Vitest unit suite
npm run lint --prefix ui # Run ESLint
npm run build --prefix ui # Type-check (tsc -b) and build dist/
```

## Key Entrypoints

- `src/api.ts`: Same-origin `/api` client and typed request/response helpers.
- `src/types.ts`: Shared frontend domain and API payload TypeScript contracts.
- `src/App.tsx`: Top-level Command Center state, navigation, and inline workspace views.
- `src/components/`: Feature workspaces (`FoodLibrary/`, `MealBuilder/`, `optimize/`, `tabs/`, `modals/`, `shared/`).
