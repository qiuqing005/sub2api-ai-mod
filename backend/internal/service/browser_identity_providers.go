package service

import "github.com/Wei-Shaw/sub2api/internal/config"

func ProvideBrowserIdentityService(store BrowserIdentityStore, settings SettingRepository, accounts AccountRepository, proxies ProxyRepository, cfg *config.Config, profiles *TLSFingerprintProfileService) (*BrowserIdentityService, error) {
	s, err := NewBrowserIdentityService(store, settings, accounts, proxies, cfg)
	if err == nil {
		s.profiles = profiles
	}
	return s, err
}

func ProvideAntigravityClientFactory(upstream HTTPUpstream, profiles *TLSFingerprintProfileService, browser *BrowserIdentityService) *AntigravityClientFactory {
	f := NewAntigravityClientFactory(upstream, profiles)
	f.browser = browser
	return f
}

func ProvideGatewayService(accounts AccountRepository, groups GroupRepository, logs UsageLogRepository, usage UsageBillingRepository,
	users UserRepository, subs UserSubscriptionRepository, rates UserGroupRateRepository, cache GatewayCache, cfg *config.Config,
	snapshots *SchedulerSnapshotService, concurrency *ConcurrencyService, billing *BillingService, limits *RateLimitService,
	billingCache *BillingCacheService, identity *IdentityService, upstream HTTPUpstream, deferred *DeferredService,
	tokens *ClaudeTokenProvider, sessions SessionLimitCache, rpm RPMCache, digests *DigestSessionStore, settings *SettingService,
	profiles *TLSFingerprintProfileService, channels *ChannelService, pricing *ModelPricingResolver, routes *CompositeRouteResolver,
	notify *BalanceNotifyService, quotas UserPlatformQuotaRepository, browser *BrowserIdentityService) *GatewayService {
	s := NewGatewayService(accounts, groups, logs, usage, users, subs, rates, cache, cfg, snapshots, concurrency, billing, limits,
		billingCache, identity, upstream, deferred, tokens, sessions, rpm, digests, settings, profiles, channels, pricing, routes, notify, quotas)
	s.browserIdentity = browser
	return s
}

func ProvideGeminiMessagesCompatService(accounts AccountRepository, groups GroupRepository, cache GatewayCache,
	snapshots *SchedulerSnapshotService, tokens *GeminiTokenProvider, limits *RateLimitService, upstream HTTPUpstream,
	antigravity *AntigravityGatewayService, cfg *config.Config, browser *BrowserIdentityService) *GeminiMessagesCompatService {
	s := NewGeminiMessagesCompatService(accounts, groups, cache, snapshots, tokens, limits, upstream, antigravity, cfg)
	s.browserIdentity = browser
	return s
}

func ProvideAntigravityGatewayService(accounts AccountRepository, cache GatewayCache, snapshots *SchedulerSnapshotService, tokens *AntigravityTokenProvider, limits *RateLimitService, upstream HTTPUpstream, settings *SettingService, internal500 Internal500CounterCache, profiles *TLSFingerprintProfileService, browser *BrowserIdentityService) *AntigravityGatewayService {
	s := NewAntigravityGatewayService(accounts, cache, snapshots, tokens, limits, upstream, settings, internal500, profiles)
	s.browserIdentity = browser
	return s
}
