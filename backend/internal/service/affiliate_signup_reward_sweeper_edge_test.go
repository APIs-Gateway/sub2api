//go:build unit

package service

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// 后台扫描器的边界分支：nil 接收者、不启动的条件、leader 锁没拿到、关停后不再扫。

// stubSweepLeaderLock 记录加锁 / 解锁次数，acquire 决定这次能不能拿到锁。
type stubSweepLeaderLock struct {
	mu       sync.Mutex
	acquire  bool
	err      error
	tries    int
	releases int
}

func (l *stubSweepLeaderLock) TryAcquireLeaderLock(_ context.Context, _, _ string, _ time.Duration) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.tries++
	return l.acquire, l.err
}

func (l *stubSweepLeaderLock) ReleaseLeaderLock(_ context.Context, _, _ string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.releases++
	return nil
}

func (l *stubSweepLeaderLock) counts() (int, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.tries, l.releases
}

// TestAffiliateSignupRewardSweeper_NilReceiverIsSafe nil 接收者调用 SetLeaderLock / Stop 不 panic。
func TestAffiliateSignupRewardSweeper_NilReceiverIsSafe(t *testing.T) {
	t.Parallel()

	var sw *AffiliateSignupRewardSweeper
	require.NotPanics(t, func() {
		sw.SetLeaderLock(&stubSweepLeaderLock{}, nil)
		sw.Start()
		sw.Stop()
	})
}

// TestAffiliateSignupRewardSweeper_SetLeaderLockInjects 注入的 leader 锁和 db 被保存下来。
func TestAffiliateSignupRewardSweeper_SetLeaderLockInjects(t *testing.T) {
	t.Parallel()

	sw := NewAffiliateSignupRewardSweeper(nil, signupRewardSweepInterval)
	lock := &stubSweepLeaderLock{}
	db := &sql.DB{}
	sw.SetLeaderLock(lock, db)
	require.Same(t, lock, sw.lockCache)
	require.Same(t, db, sw.db)
}

// TestAffiliateSignupRewardSweeper_StartGuards 缺少 points 或周期 <= 0 时 Start 什么都不起，Stop 仍能立刻返回。
func TestAffiliateSignupRewardSweeper_StartGuards(t *testing.T) {
	t.Parallel()

	prepo := &pointsEarnRepo{}
	pts := newEarnPointsService(minSpendSettings("5", "1"), &pointsEarnAffiliateRepo{}, prepo)

	for name, sw := range map[string]*AffiliateSignupRewardSweeper{
		"points 为 nil": NewAffiliateSignupRewardSweeper(nil, time.Millisecond),
		"周期为 0":        NewAffiliateSignupRewardSweeper(pts, 0),
		"周期为负":         NewAffiliateSignupRewardSweeper(pts, -time.Second),
	} {
		t.Run(name, func(t *testing.T) {
			sw.Start()
			done := make(chan struct{})
			go func() { sw.Stop(); close(done) }()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("没有启动后台循环时 Stop 也应当立刻返回")
			}
			require.Zero(t, prepo.sweepListCalls, "没启动就不该扫")
		})
	}
}

// TestAffiliateSignupRewardSweeper_RunOnceLeaderLockNotAcquired 没拿到 leader 锁：这一轮什么都不做，也不解锁。
func TestAffiliateSignupRewardSweeper_RunOnceLeaderLockNotAcquired(t *testing.T) {
	t.Parallel()

	prepo := &pointsEarnRepo{
		sweepCandidates: []SignupRewardCandidate{{InviteeID: 3, InviterID: 200}},
		sweepSums:       []UsageCostSum{usdSum(3, 99)},
	}
	pts := newEarnPointsService(minSpendSettings("5", "1"), &pointsEarnAffiliateRepo{}, prepo)
	sw := NewAffiliateSignupRewardSweeper(pts, signupRewardSweepInterval)
	lock := &stubSweepLeaderLock{acquire: false}
	sw.SetLeaderLock(lock, nil)

	sw.runOnce()

	tries, releases := lock.counts()
	require.Equal(t, 1, tries)
	require.Zero(t, releases, "没拿到锁就没有锁可放")
	require.Zero(t, prepo.sweepListCalls, "别的实例是 leader 时本实例不扫")
	require.Empty(t, prepo.signupCalls)
}

// TestAffiliateSignupRewardSweeper_RunOnceLeaderLockAcquired 拿到锁：照常扫描，跑完释放锁。
func TestAffiliateSignupRewardSweeper_RunOnceLeaderLockAcquired(t *testing.T) {
	t.Parallel()

	prepo := &pointsEarnRepo{
		sweepCandidates: []SignupRewardCandidate{{InviteeID: 3, InviterID: 200}},
		sweepSums:       []UsageCostSum{usdSum(3, 99)},
	}
	pts := newEarnPointsService(minSpendSettings("5", "1"), &pointsEarnAffiliateRepo{}, prepo)
	sw := NewAffiliateSignupRewardSweeper(pts, signupRewardSweepInterval)
	lock := &stubSweepLeaderLock{acquire: true}
	sw.SetLeaderLock(lock, nil)

	sw.runOnce()

	tries, releases := lock.counts()
	require.Equal(t, 1, tries)
	require.Equal(t, 1, releases, "扫完要释放 leader 锁")
	require.Len(t, prepo.signupCalls, 1)
}

// TestAffiliateSignupRewardSweeper_RunOnceAfterStopDoesNotScan 关停之后 stopCtx 已取消，
// 即使还有一轮被调度到，也在批循环入口就退出，不再碰数据库。
func TestAffiliateSignupRewardSweeper_RunOnceAfterStopDoesNotScan(t *testing.T) {
	t.Parallel()

	prepo := &pointsEarnRepo{
		sweepCandidates: []SignupRewardCandidate{{InviteeID: 3, InviterID: 200}},
		sweepSums:       []UsageCostSum{usdSum(3, 99)},
	}
	pts := newEarnPointsService(minSpendSettings("5", "1"), &pointsEarnAffiliateRepo{}, prepo)
	sw := NewAffiliateSignupRewardSweeper(pts, signupRewardSweepInterval)
	sw.Stop()

	sw.runOnce()

	require.Zero(t, prepo.sweepListCalls)
	require.Empty(t, prepo.signupCalls)
}

// TestAffiliateSignupRewardSweeper_ListErrorStopsRunAndKeepsCursor 名单查询出错：停这一轮，游标不动，
// 下一轮从同一位置重试；错误只记日志，不向外冒。
func TestAffiliateSignupRewardSweeper_ListErrorStopsRunAndKeepsCursor(t *testing.T) {
	t.Parallel()

	prepo := &pointsEarnRepo{sweepListErr: errors.New("db down")}
	pts := newEarnPointsService(minSpendSettings("5", "1"), &pointsEarnAffiliateRepo{}, prepo)
	sw := NewAffiliateSignupRewardSweeper(pts, signupRewardSweepInterval)
	sw.cursor = 42

	require.NotPanics(t, func() { sw.runOnce() })
	require.Equal(t, int64(42), sw.cursor, "出错时游标不能推进")
	require.Equal(t, 1, prepo.sweepListCalls, "出错后这一轮不再继续扫下一批")
	require.Empty(t, prepo.signupCalls)
}

// TestAffiliateSignupRewardSweeper_BatchCapPerRun 单轮最多扫 signupRewardSweepMaxBatchesPerRun 批：
// 剩下的靠游标留给下一轮，下一轮从游标处接着扫，扫到末尾再回绕。
func TestAffiliateSignupRewardSweeper_BatchCapPerRun(t *testing.T) {
	t.Parallel()

	total := signupRewardSweepBatchSize*signupRewardSweepMaxBatchesPerRun + signupRewardSweepBatchSize/2
	candidates := make([]SignupRewardCandidate, 0, total)
	for i := 1; i <= total; i++ {
		// 没有任何用量：一个都不会发，只看游标怎么走。
		candidates = append(candidates, SignupRewardCandidate{InviteeID: int64(i), InviterID: int64(total + i)})
	}
	prepo := &pointsEarnRepo{sweepCandidates: candidates}
	pts := newEarnPointsService(minSpendSettings("5", "1"), &pointsEarnAffiliateRepo{}, prepo)
	sw := NewAffiliateSignupRewardSweeper(pts, signupRewardSweepInterval)

	sw.runOnce()
	require.Equal(t, signupRewardSweepMaxBatchesPerRun, prepo.listCalls(), "单轮批数封顶")
	require.Equal(t, int64(signupRewardSweepBatchSize*signupRewardSweepMaxBatchesPerRun), sw.cursor, "游标停在第 10 批末尾，剩下的留给下一轮")
	require.Empty(t, prepo.signupCalls)

	sw.runOnce()
	require.Equal(t, signupRewardSweepMaxBatchesPerRun+1, prepo.listCalls(), "下一轮从游标处接着扫，剩下不满一批")
	require.Zero(t, sw.cursor, "扫到末尾后游标回绕")
}
