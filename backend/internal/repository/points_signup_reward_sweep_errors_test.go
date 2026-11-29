//go:build unit

package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// 邀请奖励后台扫描相关仓储方法的错误分支。
// 用 sqlmock 注入每一步的失败，不碰真实数据库；真实 SQL 的行为由 integration 测试覆盖。

func newSweepErrorRepo(t *testing.T) (service.PointsRepository, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })
	return NewPointsRepository(client, nil), mock
}

var sweepSince = time.Date(2026, 11, 28, 14, 1, 0, 0, time.UTC)

func TestGrantSignupReward_InviterActiveCheckError(t *testing.T) {
	repo, mock := newSweepErrorRepo(t)
	boom := errors.New("pg gone")

	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM users`).WillReturnError(boom)
	mock.ExpectRollback()

	applied, err := repo.GrantSignupReward(context.Background(), service.SignupRewardInput{InviterID: 1, SourceUserID: 2, Points: 5})
	require.ErrorIs(t, err, boom)
	require.ErrorContains(t, err, "check inviter active")
	require.False(t, applied)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestListSignupRewardCandidates_Errors(t *testing.T) {
	boom := errors.New("pg gone")

	t.Run("入参不合法直接返回", func(t *testing.T) {
		repo, mock := newSweepErrorRepo(t)
		got, err := repo.ListSignupRewardCandidates(context.Background(), sweepSince, 0, 0)
		require.NoError(t, err)
		require.Empty(t, got)
		got, err = repo.ListSignupRewardCandidates(context.Background(), time.Time{}, 0, 10)
		require.NoError(t, err)
		require.Empty(t, got)
		require.NoError(t, mock.ExpectationsWereMet(), "不该碰数据库")
	})

	t.Run("设置语句超时失败", func(t *testing.T) {
		repo, mock := newSweepErrorRepo(t)
		mock.ExpectBegin()
		mock.ExpectExec(`SET LOCAL statement_timeout`).WillReturnError(boom)
		mock.ExpectRollback()

		got, err := repo.ListSignupRewardCandidates(context.Background(), sweepSince, 0, 10)
		require.ErrorIs(t, err, boom)
		require.ErrorContains(t, err, "set statement_timeout")
		require.Nil(t, got)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("查询失败", func(t *testing.T) {
		repo, mock := newSweepErrorRepo(t)
		mock.ExpectBegin()
		mock.ExpectExec(`SET LOCAL statement_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(`FROM user_affiliates`).WillReturnError(boom)
		mock.ExpectRollback()

		got, err := repo.ListSignupRewardCandidates(context.Background(), sweepSince, 0, 10)
		require.ErrorIs(t, err, boom)
		require.ErrorContains(t, err, "list signup reward candidates")
		require.Nil(t, got)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("扫描行失败", func(t *testing.T) {
		repo, mock := newSweepErrorRepo(t)
		mock.ExpectBegin()
		mock.ExpectExec(`SET LOCAL statement_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(`FROM user_affiliates`).WillReturnRows(
			sqlmock.NewRows([]string{"user_id", "inviter_id"}).AddRow("not-a-number", "x"))
		mock.ExpectRollback()

		got, err := repo.ListSignupRewardCandidates(context.Background(), sweepSince, 0, 10)
		require.ErrorContains(t, err, "scan signup reward candidate")
		require.Nil(t, got)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("迭代中途出错", func(t *testing.T) {
		repo, mock := newSweepErrorRepo(t)
		mock.ExpectBegin()
		mock.ExpectExec(`SET LOCAL statement_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(`FROM user_affiliates`).WillReturnRows(
			sqlmock.NewRows([]string{"user_id", "inviter_id"}).AddRow(int64(1), int64(2)).AddRow(int64(3), int64(4)).RowError(1, boom))
		mock.ExpectRollback()

		got, err := repo.ListSignupRewardCandidates(context.Background(), sweepSince, 0, 10)
		require.ErrorIs(t, err, boom)
		require.ErrorContains(t, err, "iterate signup reward candidates")
		require.Nil(t, got)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("成功", func(t *testing.T) {
		repo, mock := newSweepErrorRepo(t)
		mock.ExpectBegin()
		mock.ExpectExec(`SET LOCAL statement_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(`FROM user_affiliates`).WillReturnRows(
			sqlmock.NewRows([]string{"user_id", "inviter_id"}).AddRow(int64(1), int64(2)).AddRow(int64(3), int64(4)))
		mock.ExpectCommit()

		got, err := repo.ListSignupRewardCandidates(context.Background(), sweepSince, 0, 10)
		require.NoError(t, err)
		require.Equal(t, []service.SignupRewardCandidate{{InviteeID: 1, InviterID: 2}, {InviteeID: 3, InviterID: 4}}, got)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestSumUsageActualCost_Errors(t *testing.T) {
	boom := errors.New("pg gone")
	cols := []string{"user_id", "is_cny", "sum"}

	t.Run("空入参直接返回", func(t *testing.T) {
		repo, mock := newSweepErrorRepo(t)
		got, err := repo.SumUsageActualCost(context.Background(), nil)
		require.NoError(t, err)
		require.Empty(t, got)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("设置语句超时失败", func(t *testing.T) {
		repo, mock := newSweepErrorRepo(t)
		mock.ExpectBegin()
		mock.ExpectExec(`SET LOCAL statement_timeout`).WillReturnError(boom)
		mock.ExpectRollback()

		got, err := repo.SumUsageActualCost(context.Background(), []int64{1})
		require.ErrorIs(t, err, boom)
		require.Nil(t, got)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("查询失败", func(t *testing.T) {
		repo, mock := newSweepErrorRepo(t)
		mock.ExpectBegin()
		mock.ExpectExec(`SET LOCAL statement_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(`FROM usage_logs`).WillReturnError(boom)
		mock.ExpectRollback()

		got, err := repo.SumUsageActualCost(context.Background(), []int64{1, 2})
		require.ErrorIs(t, err, boom)
		require.ErrorContains(t, err, "sum usage actual cost")
		require.Nil(t, got)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("扫描行失败", func(t *testing.T) {
		repo, mock := newSweepErrorRepo(t)
		mock.ExpectBegin()
		mock.ExpectExec(`SET LOCAL statement_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(`FROM usage_logs`).WillReturnRows(sqlmock.NewRows(cols).AddRow("not-a-number", true, 1.5))
		mock.ExpectRollback()

		got, err := repo.SumUsageActualCost(context.Background(), []int64{1})
		require.ErrorContains(t, err, "scan usage actual cost")
		require.Nil(t, got)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("迭代中途出错", func(t *testing.T) {
		repo, mock := newSweepErrorRepo(t)
		mock.ExpectBegin()
		mock.ExpectExec(`SET LOCAL statement_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(`FROM usage_logs`).WillReturnRows(
			sqlmock.NewRows(cols).AddRow(int64(1), false, 1.5).AddRow(int64(2), true, 2.5).RowError(1, boom))
		mock.ExpectRollback()

		got, err := repo.SumUsageActualCost(context.Background(), []int64{1, 2})
		require.ErrorIs(t, err, boom)
		require.ErrorContains(t, err, "iterate usage actual cost")
		require.Nil(t, got)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("成功时额度行和人民币行分开返回", func(t *testing.T) {
		repo, mock := newSweepErrorRepo(t)
		mock.ExpectBegin()
		mock.ExpectExec(`SET LOCAL statement_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(`FROM usage_logs`).WillReturnRows(
			sqlmock.NewRows(cols).AddRow(int64(1), false, 1.5).AddRow(int64(1), true, 2.5))
		mock.ExpectCommit()

		got, err := repo.SumUsageActualCost(context.Background(), []int64{1})
		require.NoError(t, err)
		require.Equal(t, []service.UsageCostSum{
			{UserID: 1, ActualCost: 1.5},
			{UserID: 1, ActualCost: 2.5, CostUnitCNY: true},
		}, got)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}
