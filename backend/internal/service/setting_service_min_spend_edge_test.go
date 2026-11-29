//go:build unit

package service

import (
	"context"
	"errors"
	"math"
	"strconv"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

// 邀请奖励消费门槛的设置读写边界：落库前夹紧 / 回落默认值，读出时夹紧，起点读取出错要报错而不是当成未设置。

func minSpendString(v float64) string { return strconv.FormatFloat(v, 'f', 8, 64) }

func TestBuildSystemSettingsUpdates_MinSpendClampsAndDefaults(t *testing.T) {
	t.Parallel()

	svc := NewSettingService(&settingUpdateRepoStub{}, nil)

	cases := map[string]struct {
		in   float64
		want float64
	}{
		"负数回落默认值":   {in: -1, want: AffiliateSignupRewardMinSpendDefault},
		"NaN回落默认值":  {in: math.NaN(), want: AffiliateSignupRewardMinSpendDefault},
		"+Inf回落默认值": {in: math.Inf(1), want: AffiliateSignupRewardMinSpendDefault},
		"-Inf回落默认值": {in: math.Inf(-1), want: AffiliateSignupRewardMinSpendDefault},
		"超过上限被夹紧":   {in: AffiliateSignupRewardMinSpendMax * 10, want: AffiliateSignupRewardMinSpendMax},
		"正常值原样":     {in: 2.5, want: 2.5},
		"零":         {in: 0, want: 0},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			updates, err := svc.buildSystemSettingsUpdates(context.Background(), &SystemSettings{AffiliateSignupRewardMinSpend: tc.in})
			require.NoError(t, err)
			require.Equal(t, minSpendString(tc.want), updates[SettingKeyAffiliateSignupRewardMinSpend])
		})
	}
}

func TestParseSettings_MinSpendClampsAndRejectsBadValues(t *testing.T) {
	t.Parallel()

	svc := NewSettingService(&settingRepoStub{values: map[string]string{}}, &config.Config{})

	got := svc.parseSettings(map[string]string{SettingKeyAffiliateSignupRewardMinSpend: "99999999999.0"})
	require.InDelta(t, AffiliateSignupRewardMinSpendMax, got.AffiliateSignupRewardMinSpend, 1e-9, "超过上限的值读出时夹紧")

	got = svc.parseSettings(map[string]string{SettingKeyAffiliateSignupRewardMinSpend: " 2.50000000 "})
	require.InDelta(t, 2.5, got.AffiliateSignupRewardMinSpend, 1e-9)

	for _, raw := range []string{"abc", "-1", "NaN", "Inf", ""} {
		got = svc.parseSettings(map[string]string{SettingKeyAffiliateSignupRewardMinSpend: raw})
		require.Zero(t, got.AffiliateSignupRewardMinSpend, "raw=%q 写坏的值读成 0（不启用门槛）", raw)
	}
}

// failingSinceRepo 让读生效起点这一个键返回指定错误。
type failingSinceRepo struct {
	pointsEarnSettingRepo
	err error
}

func (r *failingSinceRepo) GetValue(ctx context.Context, key string) (string, error) {
	if key == SettingKeyAffiliateSignupRewardMinSpendSince {
		return "", r.err
	}
	return r.pointsEarnSettingRepo.GetValue(ctx, key)
}

func TestGetAffiliateSignupRewardMinSpendSince_ReadErrorIsReported(t *testing.T) {
	t.Parallel()

	boom := errors.New("pg timeout")
	svc := &SettingService{settingRepo: &failingSinceRepo{err: boom}}

	got, err := svc.GetAffiliateSignupRewardMinSpendSince(context.Background())
	require.ErrorIs(t, err, boom)
	require.True(t, got.IsZero(), "读不到起点不能当成已设置")

	// 键不存在才是「未设置」，不是错误。
	svc = &SettingService{settingRepo: &pointsEarnSettingRepo{values: map[string]string{}}}
	got, err = svc.GetAffiliateSignupRewardMinSpendSince(context.Background())
	require.NoError(t, err)
	require.True(t, got.IsZero())
}
