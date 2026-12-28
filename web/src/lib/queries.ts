import {
  keepPreviousData,
  QueryClient,
  queryOptions,
  useQuery,
} from "@tanstack/react-query"

import { api, isApiError } from "@/lib/api"
import type { MetricRange, UpdateState } from "@/lib/types"

export const UPDATE_BUSY_STATES = new Set<UpdateState>([
  "checking",
  "downloading",
  "waiting",
  "applying",
])

export const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      staleTime: 10_000,
      refetchOnWindowFocus: true,
      retry: (failureCount, error) => {
        if (isApiError(error) && error.status > 0 && error.status < 500) {
          return false
        }
        return failureCount < 2
      },
    },
    mutations: { retry: false },
  },
})

export const qk = {
  authState: ["auth", "state"] as const,
  tokens: ["auth", "tokens"] as const,
  version: ["version"] as const,
  overview: ["overview"] as const,
  rules: ["rules"] as const,
  rule: (id: string) => ["rules", "detail", id] as const,
  connections: (rule?: string) => ["connections", rule ?? "all"] as const,
  connectionsAll: ["connections"] as const,
  realtime: (rule?: string) => ["metrics", "realtime", rule ?? "all"] as const,
  history: (range: MetricRange, rule?: string) =>
    ["metrics", "history", range, rule ?? "all"] as const,
  top: (range: MetricRange) => ["metrics", "top", range] as const,
  logLevel: ["logs", "level"] as const,
  dns: ["dns"] as const,
  settings: ["settings"] as const,
  updateStatus: ["update", "status"] as const,
  users: ["users"] as const,
  tenants: ["tenants"] as const,
  ownTenant: ["tenant"] as const,
  cluster: ["cluster"] as const,
  node: ["node"] as const,
  aliases: ["aliases"] as const,
  gostStatus: ["gost", "status"] as const,
  gostConfig: ["gost", "config"] as const,
  gostCredentials: ["gost", "credentials"] as const,
  gostLogs: ["gost", "logs"] as const,
}

export const authStateQuery = queryOptions({
  queryKey: qk.authState,
  queryFn: api.auth.state,
  staleTime: 60_000,
  retry: 1,
})

export function useAuthState() {
  return useQuery(authStateQuery)
}

/** The signed-in user's role; members only see their tenant's resources. */
export function useSession() {
  const { data } = useAuthState()
  return {
    isAdmin: data?.role === "admin",
    // Both are false until the role is known, e.g. right after signing in.
    isMember: data?.role === "member",
    tenantId: data?.tenantId,
    tenantName: data?.tenantName,
  }
}

export function useVersion() {
  return useQuery({
    queryKey: qk.version,
    queryFn: api.system.version,
    staleTime: 5 * 60_000,
  })
}

export function useOverview() {
  return useQuery({
    queryKey: qk.overview,
    queryFn: api.system.overview,
    refetchInterval: 10_000,
  })
}

export const rulesQuery = queryOptions({
  queryKey: qk.rules,
  queryFn: async () => (await api.rules.list()).items,
})

export function useRules() {
  return useQuery(rulesQuery)
}

export function useRule(id: string) {
  return useQuery({
    queryKey: qk.rule(id),
    queryFn: () => api.rules.get(id),
  })
}

export function useConnections(
  rule: string | undefined,
  options: { refetchInterval?: number | false } = {}
) {
  return useQuery({
    queryKey: qk.connections(rule),
    queryFn: async ({ signal }) =>
      (await api.connections.list(rule, signal)).items,
    refetchInterval: options.refetchInterval ?? false,
    placeholderData: keepPreviousData,
    staleTime: 0,
  })
}

export function useRealtimeMetrics(rule?: string) {
  return useQuery({
    queryKey: qk.realtime(rule),
    queryFn: () => api.metrics.realtime(rule),
    staleTime: Infinity,
    gcTime: 0,
    refetchOnWindowFocus: false,
  })
}

export function useHistoryMetrics(range: MetricRange, rule?: string) {
  return useQuery({
    queryKey: qk.history(range, rule),
    queryFn: () => api.metrics.history(range, rule),
    placeholderData: keepPreviousData,
    refetchInterval: range === "1h" ? 60_000 : 5 * 60_000,
  })
}

export function useTopRules(range: MetricRange) {
  return useQuery({
    queryKey: qk.top(range),
    queryFn: async () => (await api.metrics.top(range)).items,
    placeholderData: keepPreviousData,
    refetchInterval: 60_000,
  })
}

export function useDnsCache() {
  return useQuery({
    queryKey: qk.dns,
    queryFn: api.dns.list,
    refetchInterval: 10_000,
  })
}

export function useLogLevel() {
  return useQuery({ queryKey: qk.logLevel, queryFn: api.logs.level })
}

export function useSettings() {
  return useQuery({ queryKey: qk.settings, queryFn: api.settings.get })
}

export function useUpdateStatus(
  enabled = true,
  options: { idleIntervalMs?: number; restarting?: boolean } = {}
) {
  const { idleIntervalMs = 30_000, restarting = false } = options
  return useQuery({
    queryKey: qk.updateStatus,
    queryFn: api.update.status,
    enabled,
    retry: false,
    staleTime: 0,
    refetchInterval: (query) => {
      const state = query.state.data?.state
      return restarting || (state && UPDATE_BUSY_STATES.has(state))
        ? 1500
        : idleIntervalMs
    },
  })
}

export function useTokens() {
  return useQuery({
    queryKey: qk.tokens,
    queryFn: async () => (await api.auth.tokens()).items,
  })
}

export function useUsers() {
  return useQuery({
    queryKey: qk.users,
    queryFn: async () => (await api.users.list()).items,
  })
}

export function useTenants(enabled = true) {
  return useQuery({
    queryKey: qk.tenants,
    queryFn: async () => (await api.tenants.list()).items,
    enabled,
    refetchInterval: enabled ? 30_000 : false,
  })
}

export function useOwnTenant(enabled = true) {
  return useQuery({
    queryKey: qk.ownTenant,
    queryFn: api.tenants.own,
    enabled,
    refetchInterval: enabled ? 30_000 : false,
  })
}

/** Alias table and built-in names; readable by administrators and members. */
export function useAliases(enabled = true) {
  return useQuery({
    queryKey: qk.aliases,
    queryFn: api.aliases.list,
    enabled,
    staleTime: 30_000,
  })
}

export function useGostStatus(enabled = true) {
  return useQuery({
    queryKey: qk.gostStatus,
    queryFn: api.gost.status,
    enabled,
    refetchInterval: enabled ? 5_000 : false,
  })
}

export function useGostConfig(enabled = true) {
  return useQuery({
    queryKey: qk.gostConfig,
    queryFn: api.gost.config,
    enabled,
    refetchOnWindowFocus: false,
  })
}

export function useGostCredentials(enabled = true) {
  return useQuery({
    queryKey: qk.gostCredentials,
    queryFn: async () => (await api.gost.credentials()).items,
    enabled,
  })
}

export function useGostLogs(enabled = true, limit = 300) {
  return useQuery({
    queryKey: qk.gostLogs,
    queryFn: async () => (await api.gost.logs(limit)).items,
    enabled,
    refetchInterval: enabled ? 4_000 : false,
  })
}
