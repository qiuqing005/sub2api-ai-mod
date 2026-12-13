import { createSharedComposable, useTimestamp } from '@vueuse/core'

// A reactive clock keeps expiry badges fresh without polling the account API.
export const NOW_TICKER_INTERVAL_MS = 30_000

export const useNowTicker = createSharedComposable(() => useTimestamp({ interval: NOW_TICKER_INTERVAL_MS }))
