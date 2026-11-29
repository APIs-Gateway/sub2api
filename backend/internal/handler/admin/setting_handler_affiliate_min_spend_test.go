//go:build unit

package admin

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// diffSettings 里「邀请奖励消费门槛」两个字段的审计变更记录：
// 值变了才记，没变不记，两个字段互相独立。
func TestDiffSettings_AffiliateSignupRewardMinSpend(t *testing.T) {
	t.Parallel()

	diff := func(before, after service.SystemSettings) []string {
		return diffSettings(&before, &after, &service.AuthSourceDefaultSettings{}, &service.AuthSourceDefaultSettings{}, UpdateSettingsRequest{})
	}

	t.Run("门槛没变不记", func(t *testing.T) {
		got := diff(
			service.SystemSettings{AffiliateSignupRewardMinSpend: 1, AffiliateSignupRewardMinSpendSince: "2026-11-28T14:01:00Z"},
			service.SystemSettings{AffiliateSignupRewardMinSpend: 1, AffiliateSignupRewardMinSpendSince: "2026-11-28T14:01:00Z"},
		)
		require.NotContains(t, got, "affiliate_signup_reward_min_spend")
		require.NotContains(t, got, "affiliate_signup_reward_min_spend_since")
	})

	t.Run("只改门槛金额", func(t *testing.T) {
		got := diff(
			service.SystemSettings{AffiliateSignupRewardMinSpend: 0},
			service.SystemSettings{AffiliateSignupRewardMinSpend: 5},
		)
		require.Contains(t, got, "affiliate_signup_reward_min_spend")
		require.NotContains(t, got, "affiliate_signup_reward_min_spend_since")
	})

	t.Run("只改生效起点", func(t *testing.T) {
		got := diff(
			service.SystemSettings{AffiliateSignupRewardMinSpend: 5},
			service.SystemSettings{AffiliateSignupRewardMinSpend: 5, AffiliateSignupRewardMinSpendSince: "2026-11-28T14:01:00Z"},
		)
		require.NotContains(t, got, "affiliate_signup_reward_min_spend")
		require.Contains(t, got, "affiliate_signup_reward_min_spend_since")
	})

	t.Run("两个都改", func(t *testing.T) {
		got := diff(
			service.SystemSettings{},
			service.SystemSettings{AffiliateSignupRewardMinSpend: 2.5, AffiliateSignupRewardMinSpendSince: "2026-11-28T14:01:00Z"},
		)
		require.Contains(t, got, "affiliate_signup_reward_min_spend")
		require.Contains(t, got, "affiliate_signup_reward_min_spend_since")
	})
}
