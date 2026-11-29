//go:build unit

package service

import (
	"context"
	"math"
	"testing"

	"github.com/stretchr/testify/require"
)

// SweepSignupRewards 的入口守卫：nil 接收者 / 缺依赖 / limit <= 0 都直接返回，什么都不查。
func TestSweepSignupRewards_GuardsReturnEarly(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	var nilSvc *PointsService
	next, granted, err := nilSvc.SweepSignupRewards(ctx, 5, sweepLimit)
	require.NoError(t, err)
	require.Zero(t, next)
	require.Zero(t, granted)

	next, granted, err = (&PointsService{}).SweepSignupRewards(ctx, 5, sweepLimit)
	require.NoError(t, err)
	require.Zero(t, next)
	require.Zero(t, granted)

	prepo := &pointsEarnRepo{
		sweepCandidates: []SignupRewardCandidate{{InviteeID: 3, InviterID: 200}},
		sweepSums:       []UsageCostSum{usdSum(3, 99)},
	}
	svc := newEarnPointsService(minSpendSettings("5", "1"), &pointsEarnAffiliateRepo{}, prepo)
	for _, limit := range []int{0, -1} {
		next, granted, err = svc.SweepSignupRewards(ctx, 5, limit)
		require.NoError(t, err)
		require.Zero(t, next)
		require.Zero(t, granted)
	}
	require.Zero(t, prepo.sweepListCalls, "limit <= 0 不该查名单")
}

// 累计消费里出现 NaN / Inf 的行直接丢掉，不污染同一个人的其他行，也不会让这个人被误判成达标。
func TestSpendInCurrentUnit_SkipsNonFiniteRows(t *testing.T) {
	t.Parallel()

	svc := newEarnPointsService(minSpendSettings("5", "1"), &pointsEarnAffiliateRepo{}, &pointsEarnRepo{})
	out := svc.spendInCurrentUnit([]UsageCostSum{
		{UserID: 1, ActualCost: math.NaN()},
		{UserID: 1, ActualCost: math.Inf(1)},
		{UserID: 1, ActualCost: math.Inf(-1), CostUnitCNY: true},
		{UserID: 2, ActualCost: 3},
		{UserID: 2, ActualCost: math.NaN()},
	})
	require.NotContains(t, out, int64(1), "只有非法行的用户没有累计消费")
	require.Contains(t, out, int64(2))
	require.False(t, math.IsNaN(out[2]) || math.IsInf(out[2], 0))
	require.Greater(t, out[2], 0.0)
}

// 金额单位换算：额度行（cost_unit 为空）与人民币行（cost_unit=1）按站点当前单位分别换算后相加。
func TestSpendInCurrentUnit_MixedUnitsUseCreditUnit(t *testing.T) {
	t.Parallel()

	svc := newEarnPointsService(minSpendSettings("5", "1"), &pointsEarnAffiliateRepo{}, &pointsEarnRepo{})

	out := svc.spendInCurrentUnit([]UsageCostSum{
		{UserID: 7, ActualCost: 2},
		{UserID: 7, ActualCost: 14, CostUnitCNY: true},
	})

	// 与 CreditUnit 自己的换算对齐：不在测试里重复写除数。
	one := svc.spendInCurrentUnit([]UsageCostSum{{UserID: 7, ActualCost: 2}})[7]
	cny := svc.spendInCurrentUnit([]UsageCostSum{{UserID: 7, ActualCost: 14, CostUnitCNY: true}})[7]
	require.InDelta(t, one+cny, out[7], 1e-9)
}
