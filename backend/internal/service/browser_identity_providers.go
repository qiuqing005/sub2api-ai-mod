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

func ProvideAntigravityGatewayService(accounts AccountRepository, cache GatewayCache, snapshots *SchedulerSnapshotService, tokens *AntigravityTokenProvider, limits *RateLimitService, upstream HTTPUpstream, settings *SettingService, internal500 Internal500CounterCache, profiles *TLSFingerprintProfileService, browser *BrowserIdentityService) *AntigravityGatewayService {
	s := NewAntigravityGatewayService(accounts, cache, snapshots, tokens, limits, upstream, settings, internal500, profiles)
	s.browserIdentity = browser
	return s
}
