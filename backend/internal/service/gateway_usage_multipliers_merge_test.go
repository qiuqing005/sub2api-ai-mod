package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRecordUsageMultipliersPreservesTemporaryAndUserRates(t *testing.T) {
	for _, tc := range []struct {
		name       string
		userRate   *float64
		hour       int
		wantToken  float64
		wantImages float64
	}{
		{name: "temporary rate replaces peak", hour: 15, wantToken: 2.5, wantImages: 2.5},
		{name: "user rate wins over temporary", userRate: new(0.8), hour: 15, wantToken: 2.4, wantImages: 0.8},
		{name: "explicit default rate is still a user override", userRate: new(1.25), hour: 15, wantToken: 3.75, wantImages: 1.25},
		{name: "zero user rate remains free", userRate: new(0.0), hour: 15},
		{name: "expiry restores group and peak", hour: 16, wantToken: 3.75, wantImages: 1.25},
		{name: "off peak after expiry", hour: 20, wantToken: 1.25, wantImages: 1.25},
	} {
		t.Run(tc.name, func(t *testing.T) {
			group := newPeakGroup(true, "14:00", "18:00", 3)
			group.ID = 202
			group.RateMultiplier = 1.25
			group.TemporaryRateEnabled = true
			group.TemporaryRateMultiplier = 2.5
			expires := at(16, 0)
			group.TemporaryRateExpiresAt = &expires
			repo := &userGroupRateResolverRepoStub{rate: tc.userRate}
			svc := &GatewayService{userGroupRateRepo: repo}
			pricingAt := at(tc.hour, 0)

			token, image, usedAt := svc.recordUsageMultipliers(
				context.Background(),
				&APIKey{GroupID: &group.ID, Group: group},
				&User{ID: 101},
				pricingAt,
			)

			require.InDelta(t, tc.wantToken, token, 1e-12)
			require.InDelta(t, tc.wantImages, image, 1e-12)
			require.Equal(t, pricingAt, usedAt)
			require.Equal(t, 1, repo.calls)
		})
	}
}
